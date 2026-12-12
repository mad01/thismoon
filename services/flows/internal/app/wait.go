package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
)

// The reasons Wait returns.
const (
	ReasonWaiting  = "waiting"  // a selected run waits on the named wait
	ReasonFinished = "finished" // a run selected by id has finished
	ReasonTimeout  = "timeout"  // neither happened in time
)

// Selection names the runs a Wait is for and how long it may hold.
type Selection struct {
	IDs      []string      // runs by id
	Prefixes []string      // runs whose id starts with one of these
	For      string        // the wait a run must wait on; empty is any named wait
	Timeout  time.Duration // how long to hold; zero or less looks once
}

// WaitResult is what Wait found: a run and why it answers the selection,
// or the timeout with no run.
type WaitResult struct {
	Reason string         `json:"reason"`
	Run    *workflow.Info `json:"run,omitempty"`
}

// Wait returns the oldest selected run that waits on sel.For, or on any
// named wait when For is empty; a run selected by id also answers once it
// has finished. With no such run it holds until a save makes one, the
// timeout passes (ReasonTimeout, no run) or ctx ends (ctx's error). A run
// held by a limit waits on no name, so it never answers.
//
// An id names a run that exists when Wait is asked, finished or not: one
// that does not, a pruned run too, is an error that wraps
// workflow.ErrNotFound, at once. A prefix also selects runs that start
// during the wait.
//
// Wait takes the hub's wake before each look, so a save during the look
// still wakes it, and a look reads the hub, not the run files, except for
// a run selected by id that is not in flight: that one is read once per
// look, to see whether it has finished.
func (a *App) Wait(ctx context.Context, sel Selection) (WaitResult, error) {
	if err := a.checkSelection(sel); err != nil {
		return WaitResult{}, err
	}
	if err := a.checkRunsExist(sel.IDs); err != nil {
		return WaitResult{}, err
	}
	var timeUp <-chan time.Time
	if sel.Timeout > 0 {
		timer := time.NewTimer(sel.Timeout)
		defer timer.Stop()
		timeUp = timer.C
	}
	for {
		changed := a.hub.subscribe()
		res, ok, err := a.look(sel)
		if err != nil || ok {
			return res, err
		}
		if timeUp == nil {
			return WaitResult{Reason: ReasonTimeout}, nil
		}
		select {
		case <-changed:
		case <-timeUp:
			return WaitResult{Reason: ReasonTimeout}, nil
		case <-ctx.Done():
			return WaitResult{}, ctx.Err()
		}
	}
}

// look returns the oldest run that answers sel now, and false when none
// does.
func (a *App) look(sel Selection) (WaitResult, bool, error) {
	var found []WaitResult
	offHub := make(map[string]bool, len(sel.IDs)) // selected ids not in flight
	for _, id := range sel.IDs {
		offHub[id] = true
	}
	a.hub.scan(func(in workflow.Info) {
		delete(offHub, in.ID)
		if reason := sel.reason(in); reason != "" {
			found = append(found, WaitResult{Reason: reason, Run: &in})
		}
	})
	for _, id := range sel.IDs {
		if !offHub[id] {
			continue
		}
		e, err := a.engineOf(id)
		if err != nil {
			return WaitResult{}, false, err
		}
		in, ok, err := e.eng.Find(id)
		if err != nil {
			return WaitResult{}, false, err
		}
		if reason := sel.reason(in); ok && reason != "" {
			found = append(found, WaitResult{Reason: reason, Run: &in})
		}
	}
	if len(found) == 0 {
		return WaitResult{}, false, nil
	}
	return slices.MinFunc(
		found,
		func(x, y WaitResult) int { return olderFirst(*x.Run, *y.Run) },
	), true, nil
}

// reason returns why the run in answers sel, or "" when it does not.
func (sel Selection) reason(in workflow.Info) string {
	byID := slices.Contains(sel.IDs, in.ID)
	if !byID && !slices.ContainsFunc(sel.Prefixes, func(p string) bool {
		return strings.HasPrefix(in.ID, p)
	}) {
		return ""
	}
	switch {
	case in.Status == workflow.StatusWaiting && in.Wait != "" && (sel.For == "" || in.Wait == sel.For):
		return ReasonWaiting
	case byID && in.Status.Finished():
		return ReasonFinished
	}
	return ""
}

// checkSelection returns an error for a selection no run can ever answer:
// no id and no prefix, an id or prefix of no declared workflow, or a For
// that names no wait step of the workflows selected.
func (a *App) checkSelection(sel Selection) error {
	if len(sel.IDs) == 0 && len(sel.Prefixes) == 0 {
		return fmt.Errorf("%w: a wait needs a run id or an id prefix", ErrBadInput)
	}
	selected := map[string]*engine{}
	for _, id := range sel.IDs {
		e, err := a.engineOf(id)
		if err != nil {
			return err
		}
		selected[e.def.Name] = e
	}
	for _, p := range sel.Prefixes {
		if p == "" {
			return fmt.Errorf("%w: an id prefix cannot be empty", ErrBadInput)
		}
		owners := 0
		for _, name := range a.names {
			if mayOwn(name, p) {
				selected[name] = a.engines[name]
				owners++
			}
		}
		if owners == 0 {
			return fmt.Errorf("%w: no declared workflow has runs whose id starts with %q",
				ErrUnknownWorkflow, p)
		}
	}
	if sel.For == "" {
		return nil
	}
	for _, e := range selected {
		if e.def.HasWait(sel.For) {
			return nil
		}
	}
	return fmt.Errorf("%w: no workflow the wait selects has a wait step %q", ErrBadInput, sel.For)
}

// checkRunsExist returns an error that wraps workflow.ErrNotFound for the
// first of ids that names no run now. A run in flight is in the hub; any
// other is read once. Each id belongs to a declared workflow
// (checkSelection).
func (a *App) checkRunsExist(ids []string) error {
	inFlight := map[string]bool{}
	a.hub.scan(func(in workflow.Info) {
		if slices.Contains(ids, in.ID) {
			inFlight[in.ID] = true
		}
	})
	for _, id := range ids {
		if inFlight[id] {
			continue
		}
		e, err := a.engineOf(id)
		if err != nil {
			return err
		}
		if _, ok, err := e.eng.Find(id); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("%w: run %s; a wait by id is for a run that exists, "+
				"and a wait by prefix also sees runs that start later", workflow.ErrNotFound, id)
		}
	}
	return nil
}
