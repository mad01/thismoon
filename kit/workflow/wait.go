package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"
)

// Resume sends value, as JSON, to the WaitFor called name in the run id.
// When the run waits on name, the wait ends with value and the run is
// due: the next Tick or Advance carries on with it. Otherwise the run
// keeps value in its own record until its WaitFor on name takes it,
// without suspending; a second value for name sent before then replaces
// the first. A run uses each name once, so a value for a name it has
// passed, or never reaches, stays in its record unused. Resume of a run
// that does not exist returns an error that wraps ErrNotFound, and of a
// run that has finished, one that wraps ErrFinished.
//
// Any other error means: send the value again. The value may still
// arrive, since an advance under way carries it whether or not the save
// landed; a repeat is safe, because the last value for a name wins.
func (e *Engine) Resume(id, name string, value any) error {
	if err := checkID(id); err != nil {
		return err
	}
	if name == "" {
		return errors.New("workflow: resume needs a name")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("workflow: encode resume value: %w", err)
	}
	l := e.lockRun(id)
	defer l.mu.Unlock()
	rec, err := e.load(id)
	if err != nil {
		e.forgetMissing(id, l, err)
		return err
	}
	if rec.Status.Finished() {
		return fmt.Errorf("%w: %s is %s", ErrFinished, id, rec.Status)
	}
	rec.Inbox[name] = raw
	took := rec.takeInbox(e.now())
	if l.adv != nil {
		// The advance under way holds the run as loaded before this save;
		// its next save merges the value, so it does not write over it.
		// Staged before the save: a save that fails after its write landed
		// would otherwise leave the value on disk for that advance to erase.
		l.adv.inbox[name] = raw
	}
	err = e.save(rec)
	if took {
		// The wait ended, so the run is due, also when err is set: the write
		// may have landed.
		e.wakeTicks()
	}
	return err
}

// WaitFor returns the value Resume sends this run for name, with ok true.
// A value sent before the run got here is taken at once; otherwise
// WaitFor suspends the run until one comes. When timeout passes first it
// returns ok false; a zero timeout waits with no limit.
func WaitFor[T any](r *Run, name string, timeout time.Duration) (T, bool, error) {
	var zero T
	w, err := r.entry(name, kindWait)
	if err != nil {
		return zero, false, err
	}
	if !w.Done {
		if err := r.takeOrSuspend(name, w, timeout); err != nil {
			return zero, false, err
		}
	}
	if w.TimedOut {
		return zero, false, nil
	}
	v, err := decode[T](name, w.Result)
	return v, err == nil, err
}

// takeOrSuspend ends the run's wait w on name with the value its inbox
// holds, or with a timeout once the deadline has passed, and saves the
// run, all under the run's lock; otherwise it suspends the run. A value
// Resume sends after the lock is released is merged when settle saves the
// run as waiting, so no value is missed.
func (r *Run) takeOrSuspend(name string, w *entry, timeout time.Duration) error {
	now := r.engine.now()
	if w.WakeAt.IsZero() && timeout > 0 {
		w.WakeAt = now.Add(timeout)
	}
	r.lock.mu.Lock()
	defer r.lock.mu.Unlock()
	r.mergeInbox()
	if raw, ok := r.rec.Inbox[name]; ok {
		delete(r.rec.Inbox, name)
		w.Done, w.Result = true, raw
		return r.saveLocked()
	}
	if w.WakeAt.IsZero() || now.Before(w.WakeAt) {
		return r.suspend(w.WakeAt, name)
	}
	w.Done, w.TimedOut = true, true
	return r.saveLocked()
}

// mergeInbox moves the values Resume sent during the advance into the
// run's record, once. The caller holds the run's lock.
func (r *Run) mergeInbox() {
	maps.Copy(r.rec.Inbox, r.lock.adv.inbox)
	clear(r.lock.adv.inbox)
}

// takeInbox ends the wait of a run that waits on a name its inbox holds:
// the wait takes the value and the run is due at now. It reports whether
// it ended the wait. Resume and settle call it before they save, so no run
// is saved waiting on a value it holds.
func (rec *record) takeInbox(now time.Time) bool {
	raw, ok := rec.Inbox[rec.Wait]
	w := rec.Steps[rec.Wait]
	if !ok || rec.Status != StatusWaiting || w == nil || w.Kind != kindWait {
		return false
	}
	w.Done, w.Result = true, raw
	delete(rec.Inbox, rec.Wait)
	rec.Wait, rec.WakeAt = "", now
	return true
}
