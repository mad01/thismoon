package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ErrSuspended ends an advance. Sleep, WaitFor, Await, a step that waits
// for its next try and a step whose try Config.Gate holds return it; the
// workflow function returns it, wrapped or not, and the engine saves the
// run as waiting.
var ErrSuspended = errors.New("workflow: run suspended")

// Run is one advance of a run, handed to its Func. It is not safe for use
// by more than one goroutine.
type Run struct {
	ctx    context.Context
	engine *Engine
	rec    *record
	fn     Func
	lock   *runLock // the run's lock, taken around each save, never held while fn runs

	// Set by the call that suspends the run.
	suspended bool
	wake      time.Time
	wait      string // the WaitFor name
	awaiting  string
	held      string // why Config.Gate held the run, when it did

	attempt int // the try whose step function is running; 0 outside one

	fault    error // a store error that ended the advance; the run stays running
	panicked bool  // the Func panicked
}

// call runs the run's Func. A panic in it fails the run, not the process:
// a run left running would be due again after a restart, and panic again.
func (r *Run) call() (err error) {
	defer func() {
		if v := recover(); v != nil {
			r.panicked = true
			err = fmt.Errorf("workflow: run %s panicked: %v", r.rec.ID, v)
		}
	}()
	return r.fn(r)
}

// storeFault ends the advance with err, an error reading or saving a run
// and not of the workflow, so the run is left running for the next Tick,
// not failed.
func (r *Run) storeFault(err error) error {
	r.fault = err
	return err
}

// ID returns the run's id.
func (r *Run) ID() string { return r.rec.ID }

// Context returns the context of this advance. Cancel ends it.
func (r *Run) Context() context.Context { return r.ctx }

// Attempt returns, while a step's function runs, the number of its try
// under way, 1 for the first: the number Config.Gate was asked about. It
// returns 0 outside a step's function.
func (r *Run) Attempt() int { return r.attempt }

// Input decodes the input the run was started with into v.
func (r *Run) Input(v any) error {
	if err := json.Unmarshal(r.rec.Input, v); err != nil {
		return fmt.Errorf("workflow: decode input: %w", err)
	}
	return nil
}

// Retry sets how often a step is tried and how long it waits between
// tries. A zero field keeps the default: 3 tries, waiting 10s and then
// 1m. The last wait repeats when there are more tries than waits.
type Retry struct {
	Tries   int
	Backoff []time.Duration
}

// policy merges the Retry values a step was given over the default; a
// later non-zero field wins.
func policy(opts []Retry) Retry {
	p := Retry{Tries: 3, Backoff: []time.Duration{10 * time.Second, time.Minute}}
	for _, o := range opts {
		if o.Tries > 0 {
			p.Tries = o.Tries
		}
		if len(o.Backoff) > 0 {
			p.Backoff = o.Backoff
		}
	}
	return p
}

// wait returns the pause before the next try, after failures failed tries.
func (p Retry) wait(failures int) time.Duration {
	return p.Backoff[min(failures, len(p.Backoff))-1]
}

// Fatal marks a step error that skips the tries left. Fatal(nil) is nil.
func Fatal(err error) error {
	if err == nil {
		return nil
	}
	return fatalError{err}
}

type fatalError struct{ err error }

func (f fatalError) Error() string { return f.err.Error() }
func (f fatalError) Unwrap() error { return f.err }

// StepError is the error Step returns for a step that failed for good: its
// tries ran out, or it returned a Fatal error. It is the same on the
// advance where the step failed and on every replay. A workflow can match
// the step by Name with errors.As. The cause is kept only as its text, so
// errors.Is cannot match it.
type StepError struct {
	Name    string // the step
	Message string // the text of the error its last try returned
}

// Error names the step and why it failed.
func (e *StepError) Error() string {
	return fmt.Sprintf("workflow: step %q failed: %s", e.Name, e.Message)
}

// Step runs fn once for the run and saves its result under name. On a
// later advance it returns the saved result and does not call fn. A
// failing fn is tried again after a pause (see Retry), which suspends the
// run; when the tries run out, or fn returns a Fatal error, Step returns a
// *StepError. Before each try, Config.Gate may hold the run (see Config).
// The result is returned as decoded from its saved JSON, on the first
// advance as on later ones.
//
// A step can run inside another step's fn. When the inner step suspends
// the run, or a store fault ends the advance, fn must return that error,
// as a workflow function must, and the outer Step returns it as it is:
// that is no try of the outer step, whose fn the next advance calls again,
// where the inner steps that finished return their saved results.
func Step[T any](
	r *Run, name string, fn func(context.Context) (T, error), retry ...Retry,
) (T, error) {
	var zero T
	e, err := r.entry(name, kindStep)
	if err != nil {
		return zero, err
	}
	if e.Done {
		if e.Error != "" {
			return zero, &StepError{Name: name, Message: e.Error}
		}
		return decode[T](name, e.Result)
	}
	if r.engine.now().Before(e.WakeAt) {
		return zero, r.suspend(e.WakeAt, "")
	}
	attempt := e.Tries + 1
	if err := r.askGate(name, attempt); err != nil {
		return zero, err
	}
	v, err := callStep(r, attempt, fn)
	if r.suspended || r.fault != nil {
		// Something inside fn, such as a step nested in it that waits,
		// ended the advance: no try of this step, and its entry stays.
		return zero, cmp.Or(err, r.usable())
	}
	if err != nil {
		return zero, r.stepFailed(name, e, err, policy(retry))
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, fmt.Errorf("workflow: step %q: encode result: %w", name, err)
	}
	e.Done, e.Result = true, raw
	if err := r.save(); err != nil {
		return zero, err
	}
	return decode[T](name, raw)
}

// askGate asks Config.Gate whether try attempt of step name may run now.
// It returns nil to run it; otherwise it holds the run until the time the
// gate named and returns ErrSuspended. A hold leaves the step's entry as
// it was, so it uses up no try.
func (r *Run) askGate(name string, attempt int) error {
	if r.engine.gate == nil {
		return nil
	}
	until, reason := r.engine.callGate(
		Try{Run: r.rec.ID, Workflow: r.rec.Workflow, Step: name, Attempt: attempt})
	if until.IsZero() {
		return nil
	}
	err := r.suspend(until, "")
	r.held = cmp.Or(reason, "held by the gate") // a hold is never invisible
	return err
}

// gatePanicHold is how long Config.Gate holds a run when it panics: a bug
// in the gate must not fail the runs it limits, and a hold that names the
// panic shows the bug without asking the broken gate again at once.
const gatePanicHold = time.Minute

// callGate asks Config.Gate about try. A gate that panics holds the run
// for gatePanicHold, with the panic as the reason.
func (e *Engine) callGate(try Try) (until time.Time, reason string) {
	defer func() {
		if v := recover(); v != nil {
			until = e.now().Add(gatePanicHold)
			reason = fmt.Sprintf("workflow: the gate panicked: %v", v)
		}
	}()
	return e.gate(try)
}

// callStep calls the step function fn for try attempt, which Attempt
// reports while fn runs.
func callStep[T any](r *Run, attempt int, fn func(context.Context) (T, error)) (T, error) {
	outer := r.attempt
	r.attempt = attempt
	defer func() { r.attempt = outer }()
	return fn(r.ctx)
}

// Do is Step for work that returns no value.
func (r *Run) Do(name string, fn func(context.Context) error, retry ...Retry) error {
	_, err := Step(r, name, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, fn(ctx)
	}, retry...)
	return err
}

// Sleep suspends the run until d has passed since the first advance that
// reached it.
func (r *Run) Sleep(name string, d time.Duration) error {
	e, err := r.entry(name, kindSleep)
	if err != nil || e.Done {
		return err
	}
	now := r.engine.now()
	if e.WakeAt.IsZero() {
		e.WakeAt = now.Add(d)
	}
	if now.Before(e.WakeAt) {
		return r.suspend(e.WakeAt, "")
	}
	e.Done = true
	return r.save()
}

// usable refuses a call once the run is suspended, the store has failed
// it, or its context has ended.
func (r *Run) usable() error {
	if r.fault != nil {
		return r.fault
	}
	if r.suspended {
		return ErrSuspended
	}
	return r.ctx.Err()
}

// entry returns the saved entry for name, making it on first use. It
// refuses when the run is not usable, and when name was first used by
// another kind of call.
func (r *Run) entry(name, kind string) (*entry, error) {
	if err := r.usable(); err != nil {
		return nil, err
	}
	if name == "" {
		return nil, fmt.Errorf("workflow: a %s needs a name", kind)
	}
	e, ok := r.rec.Steps[name]
	if !ok {
		e = &entry{Kind: kind}
		r.rec.Steps[name] = e
	}
	if e.Kind != kind {
		return nil, fmt.Errorf("workflow: %q is a %s, not a %s", name, e.Kind, kind)
	}
	return e, nil
}

// stepFailed counts a failed try of step name and returns what Step
// returns: a suspension until the next try, or the step's final error. A
// try that failed because the advance's context ended does not count.
func (r *Run) stepFailed(name string, e *entry, err error, p Retry) error {
	if r.ctx.Err() != nil {
		return err
	}
	e.Tries++
	var fatal fatalError
	if errors.As(err, &fatal) || e.Tries >= p.Tries {
		e.Done, e.Error = true, err.Error()
		return &StepError{Name: name, Message: e.Error}
	}
	e.WakeAt = r.engine.now().Add(p.wait(e.Tries))
	return r.suspend(e.WakeAt, "")
}

// suspend records why the advance ends and returns ErrSuspended.
func (r *Run) suspend(wake time.Time, wait string) error {
	r.suspended, r.wake, r.wait = true, wake, wait
	return ErrSuspended
}

// save saves the progress of the advance under the run's lock.
func (r *Run) save() error {
	r.lock.mu.Lock()
	defer r.lock.mu.Unlock()
	return r.saveLocked()
}

// saveLocked saves the progress of the advance, with the values Resume
// sent during it. It refuses once Cancel has reached the run: Cancel saved
// the run as cancelled, a save here would write it back as running, and
// settle saves it as cancelled instead. A failed save is a store fault.
// The caller holds the run's lock.
func (r *Run) saveLocked() error {
	if r.lock.adv.cancelled {
		return errCancelled
	}
	r.mergeInbox()
	if err := r.engine.save(r.rec); err != nil {
		return r.storeFault(err)
	}
	return nil
}

func decode[T any](name string, raw json.RawMessage) (T, error) {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("workflow: %q: decode saved value: %w", name, err)
	}
	return v, nil
}
