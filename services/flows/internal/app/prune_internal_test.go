package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
)

// fakePruner is an engine whose Remove answers what remove says, and
// counts the calls per run.
type fakePruner struct {
	runs    []workflow.Info
	listErr error
	remove  func(id string) error

	mu    sync.Mutex
	calls []string
}

func (f *fakePruner) List() ([]workflow.Info, error) { return f.runs, f.listErr }

func (f *fakePruner) Remove(id string) error {
	f.mu.Lock()
	f.calls = append(f.calls, id)
	f.mu.Unlock()
	if f.remove == nil {
		return nil
	}
	return f.remove(id)
}

func (f *fakePruner) tries(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == id {
			n++
		}
	}
	return n
}

var pruneNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// finishedAt is a completed run, created and last changed at updated.
func finishedAt(id string, updated time.Time) workflow.Info {
	return workflow.Info{
		ID:      id,
		Status:  workflow.StatusCompleted,
		Created: updated,
		Updated: updated,
	}
}

// TestPrunePassGoesOnPastRefusalsAndFaults: a run Remove refuses and a run
// it fails on are counted and the pass goes on, also into the next
// engine; a List that names a bad file still yields the runs it read;
// unfinished and newer runs are never tried.
func TestPrunePassGoesOnPastRefusalsAndFaults(t *testing.T) {
	old := pruneNow.Add(-2 * time.Hour)
	fault := errors.New("workflow: delete run demo.b: disk full")
	demo := &fakePruner{
		runs: []workflow.Info{
			finishedAt("demo.a", old), finishedAt("demo.b", old), finishedAt("demo.c", old),
			{ID: "demo.live", Status: workflow.StatusWaiting, Updated: old},
			finishedAt("demo.new", pruneNow),
		},
		remove: func(id string) error {
			switch id {
			case "demo.a":
				return fmt.Errorf("%w: run demo.a has the child run demo.x", workflow.ErrInUse)
			case "demo.b":
				return fault
			}
			return nil
		},
	}
	other := &fakePruner{
		runs:    []workflow.Info{finishedAt("other.k1", old)},
		listErr: errors.New("workflow: run other.bad left out of the list: bad json"),
	}

	st, faults := prunePass(context.Background(), []pruner{demo, other}, pruneNow.Add(-time.Hour))
	if want := (PruneState{Removed: 2, Refused: 1, Failed: 1}); st != want {
		t.Errorf("pass = %+v, want %+v", st, want)
	}
	if want := []string{fault.Error(), other.listErr.Error()}; !slices.Equal(faults, want) {
		t.Errorf("faults = %q, want %q", faults, want)
	}
	// demo.a again in a second round, as the first removed demo.c.
	tries := map[string]int{"demo.a": 2, "demo.b": 1, "demo.c": 1, "demo.live": 0, "demo.new": 0}
	for id, want := range tries {
		if got := demo.tries(id); got != want {
			t.Errorf("Remove(%s) called %d times, want %d", id, got, want)
		}
	}
	if other.tries("other.k1") != 1 {
		t.Error("other.k1 was not removed: a fault in one engine stopped the next")
	}
}

// TestPrunePassTriesARefusedRunAgain: a run refused while another due run
// exists is tried again once that one is removed, in the same pass; a
// round that removes nothing ends the pass.
func TestPrunePassTriesARefusedRunAgain(t *testing.T) {
	old := pruneNow.Add(-2 * time.Hour)
	removed := map[string]bool{}
	eng := &fakePruner{
		// List order is oldest first; the pass goes newest first, so the
		// parent, created last here, is tried before its child.
		runs: []workflow.Info{
			finishedAt("demo.stuck", old.Add(-2*time.Minute)),
			finishedAt("demo.child", old.Add(-time.Minute)),
			finishedAt("demo.parent", old),
		},
		remove: func(id string) error {
			if (id == "demo.parent" && !removed["demo.child"]) || id == "demo.stuck" {
				return workflow.ErrInUse
			}
			removed[id] = true
			return nil
		},
	}
	st, _ := prunePass(context.Background(), []pruner{eng}, pruneNow.Add(-time.Hour))
	if want := (PruneState{Removed: 2, Refused: 1}); st != want {
		t.Errorf("pass = %+v, want %+v", st, want)
	}
	if got := eng.calls; !slices.Equal(got, []string{
		"demo.parent", "demo.child", "demo.stuck", // round 1
		"demo.parent", "demo.stuck", // round 2: the parent goes
		"demo.stuck", // round 3: nothing more to remove
	}) {
		t.Errorf("Remove calls = %v", got)
	}
}

// TestPrunePassStopsWhenItsContextEnds: a pass that is under way when ctx
// ends returns after the removal in progress, and tries no other run.
func TestPrunePassStopsWhenItsContextEnds(t *testing.T) {
	old := pruneNow.Add(-2 * time.Hour)
	entered, release := make(chan struct{}), make(chan struct{})
	eng := &fakePruner{
		runs: []workflow.Info{
			finishedAt("demo.a", old),
			finishedAt("demo.b", old),
			finishedAt("demo.c", old),
		},
		remove: func(string) error {
			select {
			case entered <- struct{}{}:
				<-release
			default:
			}
			return nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan PruneState)
	go func() {
		st, _ := prunePass(ctx, []pruner{eng, eng}, pruneNow.Add(-time.Hour))
		done <- st
	}()
	<-entered
	cancel()
	close(release)
	select {
	case st := <-done:
		if st.Removed != 1 || len(eng.calls) != 1 {
			t.Errorf(
				"pass after its context ended = %+v with calls %v, want the one removal",
				st,
				eng.calls,
			)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the pass did not return after its context ended")
	}
}

// TestFaultLogLogsEachFaultOnceWhileItLasts: a fault is logged once while
// each pass meets it, and again when it comes back after a pass without it.
func TestFaultLogLogsEachFaultOnceWhileItLasts(t *testing.T) {
	var lines []string
	l := faultLog{
		logf: func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) },
	}
	l.pass([]string{"x", "y", "x"})
	l.pass([]string{"x"})
	l.pass(nil)
	l.pass([]string{"x"})
	want := []string{"flows: prune: x", "flows: prune: y", "flows: prune: x"}
	if !slices.Equal(lines, want) {
		t.Errorf("log lines = %q, want %q", lines, want)
	}
}
