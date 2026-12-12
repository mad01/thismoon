package workflow

import (
	"errors"
	"fmt"
)

// Remove deletes the finished run with id from the store, so the id is
// free for a new run; the Engine never removes a run on its own
// (docs/adr/0060). It refuses a run, and changes nothing, with an error
// that wraps ErrInUse, when the run has not finished or its advance still
// runs in this process, when its parent is in the store and has not
// finished, or when it is the parent of a run the store holds: remove a
// tree from its children up. An unknown id returns an error that wraps
// ErrNotFound, and so does a repeat of a Remove that worked. Any other
// error is a store fault, and a repeat is safe.
func (e *Engine) Remove(id string) error {
	if err := checkID(id); err != nil {
		return err
	}
	l := e.lockRun(id)
	defer l.mu.Unlock()
	var rec record
	err := e.read(id, &rec)
	if errors.Is(err, ErrNotFound) {
		// A Remove whose delete landed but whose sync of the directory
		// failed leaves no run to read; a delete again syncs it.
		derr := e.store.Delete(id)
		e.forget(id, l)
		if derr != nil {
			return derr
		}
		return err
	}
	if err != nil {
		return err
	}
	if err := e.removable(&rec, l); err != nil {
		return err
	}
	if err := e.store.Delete(id); err != nil {
		return err
	}
	e.forget(id, l)
	return nil
}

// removable returns an error that wraps ErrInUse when Remove must keep
// the run rec, whose lock l the caller holds. It reads the parent and the
// children without their locks, as cancelOrphan reads a parent, so the
// call holds one run lock only. What it reads cannot turn against it
// before the delete: a finished parent stays finished, and a finished run
// with no advance under way starts no child. It looks for children only
// when the run's record notes one, since Run.Start saves that note before
// the first child exists.
func (e *Engine) removable(rec *record, l *runLock) error {
	if !rec.Status.Finished() {
		return fmt.Errorf("%w: run %s is %s", ErrInUse, rec.ID, rec.Status)
	}
	if l.adv != nil {
		return fmt.Errorf(
			"%w: run %s is %s, but its advance still runs",
			ErrInUse,
			rec.ID,
			rec.Status,
		)
	}
	if err := e.parentFinished(rec.Info); err != nil {
		return err
	}
	if !rec.HasChildren {
		return nil
	}
	return e.childless(rec.ID)
}

// parentFinished returns an error that wraps ErrInUse when the parent of
// the run in is in the store and has not finished.
func (e *Engine) parentFinished(in Info) error {
	if in.Parent == "" {
		return nil
	}
	parent, err := e.loadInfo(in.Parent)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !parent.Status.Finished() {
		return fmt.Errorf("%w: run %s is a child of %s, which is %s",
			ErrInUse, in.ID, parent.ID, parent.Status)
	}
	return nil
}

// childless returns an error that wraps ErrInUse when a run in the store
// names id as its parent. A run the store cannot read may be such a
// child, so then it returns the read error.
func (e *Engine) childless(id string) error {
	runs, err := e.allRuns()
	if err != nil {
		return fmt.Errorf("workflow: look for the children of run %s: %w", id, err)
	}
	for _, run := range runs {
		if run.Parent == id {
			return fmt.Errorf("%w: run %s has the child run %s", ErrInUse, id, run.ID)
		}
	}
	return nil
}
