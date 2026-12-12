package app

import (
	"context"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
)

// PruneEvery is how often the app prunes finished runs, after the first
// pass it makes once the feed catch-up is done.
const PruneEvery = time.Hour

// pruneRounds bounds the rounds of one pass over a workflow. Remove
// refuses a parent while a child record exists, so a run it refuses goes
// again after the others. Declared workflows start no child runs today,
// so a second round is already rare and a third is margin.
const pruneRounds = 3

// PruneState is what the last prune pass did. The zero value is no pass
// yet; with prune_after zero no pass ever runs.
type PruneState struct {
	At      time.Time `json:"at,omitzero"` // when the last pass ended
	Removed int       `json:"removed"`     // finished runs older than prune_after it removed
	Refused int       `json:"refused"`     // such runs Remove refused as in use; tried each pass
	Failed  int       `json:"failed"`      // such runs it could not remove for another reason; logged
}

// pruner is the part of a workflow.Engine a prune pass uses.
type pruner interface {
	List() ([]workflow.Info, error)
	Remove(id string) error
}

// pruneLoop removes the finished runs whose last change is older than
// prune_after: one pass at once, then one each PruneEvery on the app's
// clock, until ctx ends. A prune_after of zero (or less) keeps every run,
// as it lets every event start and wake runs whatever its age: a pruned
// run's event could then start the run again (handleEvent).
func (a *App) pruneLoop(ctx context.Context) {
	if a.pruneAfter <= 0 {
		return
	}
	faults := faultLog{logf: log.Printf}
	for ctx.Err() == nil {
		st, msgs := prunePass(ctx, a.pruners(), a.clock.Now().Add(-a.pruneAfter))
		st.At = a.clock.Now()
		a.mu.Lock()
		a.pruned = st
		a.mu.Unlock()
		faults.pass(msgs)

		alarm, stop := a.clock.Alarm(a.clock.Now().Add(PruneEvery))
		select {
		case <-ctx.Done():
		case <-alarm:
		}
		stop()
	}
}

// pruners returns the engines in workflow name order.
func (a *App) pruners() []pruner {
	out := make([]pruner, len(a.names))
	for i, name := range a.names {
		out[i] = a.engines[name].eng
	}
	return out
}

// prunePass removes, from each engine, every finished run last changed
// before cutoff, and returns the counts and the distinct faults it met. A
// run is due when Updated is before cutoff: the same strict boundary the
// dispatcher uses to skip an event, on the same clock, so a run is due
// only once its starting event (which is older than the run's Updated)
// can no longer start it again. A fault does not stop the pass; ctx
// ending does, between two removals.
func prunePass(ctx context.Context, engines []pruner, cutoff time.Time) (PruneState, []string) {
	var st PruneState
	var faults []string
	for _, eng := range engines {
		if ctx.Err() != nil {
			break
		}
		faults = append(faults, pruneEngine(ctx, eng, cutoff, &st)...)
	}
	return st, faults
}

// pruneEngine is prunePass over one engine. It reads every run once with
// List, which can return runs and an error together, then removes the due
// runs newest first, since a child is created after its parent. A run
// Remove refuses as in use goes again after the others, for up to
// pruneRounds rounds, and only while a round removes something.
func pruneEngine(ctx context.Context, eng pruner, cutoff time.Time, st *PruneState) []string {
	var faults []string
	runs, err := eng.List()
	if err != nil {
		faults = append(faults, err.Error())
	}
	var due []string
	for _, in := range slices.Backward(runs) {
		if in.Status.Finished() && in.Updated.Before(cutoff) {
			due = append(due, in.ID)
		}
	}
	for range pruneRounds {
		if len(due) == 0 {
			break
		}
		var refused []string
		for _, id := range due {
			if ctx.Err() != nil {
				return faults
			}
			switch err := eng.Remove(id); {
			case err == nil:
				st.Removed++
			case errors.Is(err, workflow.ErrNotFound): // gone since List; nothing to count
			case errors.Is(err, workflow.ErrInUse):
				refused = append(refused, id)
			default:
				st.Failed++
				faults = append(faults, err.Error())
			}
		}
		progress := len(refused) < len(due)
		due = refused
		if !progress {
			break
		}
	}
	st.Refused += len(due)
	return faults
}

// faultLog logs the faults of prune passes, each distinct message once
// while it lasts: a message the last pass logged is not logged again, so
// a fault that stays adds no line each hour, and one that comes back after
// a pass without it is logged again.
type faultLog struct {
	logf func(format string, args ...any)
	last map[string]bool // the messages of the last pass
}

// pass logs the faults of one pass that the last pass did not have.
func (l *faultLog) pass(faults []string) {
	seen := make(map[string]bool, len(faults))
	for _, msg := range faults {
		if !l.last[msg] && !seen[msg] {
			l.logf("flows: prune: %s", msg)
		}
		seen[msg] = true
	}
	l.last = seen
}
