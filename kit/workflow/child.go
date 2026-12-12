package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Start starts the child run id of the workflow name, with input saved as
// JSON, and records this run as its parent. Engine.Start starts a run with
// no parent; a child is cancelled when its parent fails or is cancelled.
// The caller picks id, so a replay, or a repeat after a crash, reads the
// child started before and starts nothing. An invalid id, or an id held by
// a run that is not this run's child of name, is an error the workflow
// gets back. A store fault, the store failing to save this run's note that
// it has children, or to read or save the child, ends the advance and
// leaves this run running, like a failed save in Step. The child takes its
// first steps on the next Advance or Tick; Await waits for it to end.
func (r *Run) Start(name, id string, input any) error {
	if err := r.usable(); err != nil {
		return err
	}
	raw, err := r.engine.prepare(name, id, input)
	if err != nil {
		return err
	}
	if !r.rec.HasChildren {
		// On disk before the first child exists, so the cancel cascade and
		// Remove, which skip a run without it, miss no child (docs/adr/0060).
		r.rec.HasChildren = true
		if err := r.save(); err != nil {
			return err
		}
	}
	child, _, err := r.engine.create(name, id, raw, r.rec.ID)
	if err != nil {
		return r.storeFault(err)
	}
	if child.Parent != r.rec.ID || child.Workflow != name {
		return fmt.Errorf("workflow: run %s exists and is not a %s child of %s", id, name, r.rec.ID)
	}
	return nil
}

// ChildError is the error Await returns for a child run that failed or
// was cancelled.
type ChildError struct {
	ID     string // the child run
	Status Status // StatusFailed or StatusCancelled
	Reason string // the child's Info.Error
}

// Error names the child, how it ended and why.
func (e *ChildError) Error() string {
	return fmt.Sprintf("workflow: child run %s %s: %s", e.ID, e.Status, e.Reason)
}

// Await returns the output of the child run id once it has completed,
// decoded from the JSON its SetOutput saved; a child that saved none gives
// the zero T. A child that failed or was cancelled gives a *ChildError,
// and the run carries on. Until the child ends, Await suspends the run,
// which is due again once the child ends. Await reads the child on every
// advance, so it also sees a child that ended before the first Await. A
// child the store cannot read is a store fault: it ends the advance and
// leaves this run running. An invalid id is an error, and so is an id no
// run was started under, which wraps ErrNotFound. A workflow that returns
// either fails, and its failure cancels its other children, so one that
// awaits ids it did not start itself may want to handle ErrNotFound.
func Await[T any](r *Run, id string) (T, error) {
	var zero T
	if err := r.usable(); err != nil {
		return zero, err
	}
	if err := checkID(id); err != nil {
		return zero, err
	}
	child, err := r.engine.loadInfo(id)
	if errors.Is(err, ErrNotFound) {
		return zero, fmt.Errorf(
			"workflow: await %s: the run was never started: %w",
			id,
			ErrNotFound,
		)
	}
	if err != nil {
		return zero, r.storeFault(err)
	}
	if child.Parent != r.rec.ID {
		return zero, fmt.Errorf("workflow: run %s is not a child of %s", id, r.rec.ID)
	}
	switch child.Status {
	case StatusCompleted:
		if len(child.Output) == 0 {
			return zero, nil
		}
		return decode[T](id, child.Output)
	case StatusFailed, StatusCancelled:
		return zero, &ChildError{ID: id, Status: child.Status, Reason: child.Error}
	}
	r.awaiting = id
	return zero, r.suspend(time.Time{}, "")
}

// Await waits for the child run id like the package-level Await, for a
// child whose output is not needed.
func (r *Run) Await(id string) error {
	_, err := Await[json.RawMessage](r, id)
	return err
}

// SetOutput saves v, as JSON, as the run's output: Info.Output, and what
// Await in its parent returns. It is saved with the run's progress; like
// any code between steps it runs again on every advance, and the last
// call wins.
func (r *Run) SetOutput(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("workflow: encode output: %w", err)
	}
	r.rec.Output = raw
	return nil
}
