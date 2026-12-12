package workflow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
)

// double is a child workflow whose output is twice its input.
func double(r *workflow.Run) error {
	var n int
	if err := r.Input(&n); err != nil {
		return err
	}
	return r.SetOutput(2 * n)
}

// wantOutput checks that run id completed with the JSON output want.
func wantOutput(t *testing.T, e *workflow.Engine, id, want string) {
	t.Helper()
	in := info(t, e, id)
	var got bytes.Buffer
	if len(in.Output) > 0 {
		if err := json.Compact(&got, in.Output); err != nil {
			t.Fatalf("run %q output %s: %v", id, in.Output, err)
		}
	}
	if in.Status != workflow.StatusCompleted || got.String() != want {
		t.Fatalf("run %q = %q with output %s, want completed with %s", id, in.Status, &got, want)
	}
}

func TestAwaitChildren(t *testing.T) {
	c := &clock{now: t0}
	kids := []string{"kid-1", "kid-2", "kid-3"}
	cfg := workflow.Config{Now: c.Now, Workers: 3}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{
		"parent": func(r *workflow.Run) error {
			for i, id := range kids {
				if err := r.Start("double", id, i+1); err != nil {
					return err
				}
			}
			var outs []int
			for _, id := range kids {
				n, err := workflow.Await[int](r, id)
				if err != nil {
					return err
				}
				outs = append(outs, n)
			}
			return r.SetOutput(outs)
		},
		"double": double,
	})
	start(t, e, "parent", "parent", nil)
	tick(t, e)

	wantOutput(t, e, "parent", "[2,4,6]")
	if kid := info(t, e, "kid-2"); kid.Parent != "parent" || string(kid.Output) != "4" {
		t.Errorf("kid-2 parent, output = %q, %s, want parent, 4", kid.Parent, kid.Output)
	}
}

func TestAwaitSeesChildThatEndedFirst(t *testing.T) {
	c := &clock{now: t0}
	e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
		"parent": func(r *workflow.Run) error {
			if err := r.Start("double", "kid", 21); err != nil {
				return err
			}
			if err := r.Sleep("nap", time.Hour); err != nil {
				return err
			}
			n, err := workflow.Await[int](r, "kid")
			if err != nil {
				return err
			}
			return r.SetOutput(n)
		},
		"double": double,
	})
	start(t, e, "parent", "parent", nil)
	tick(t, e)
	wantStatus(t, e, "kid", workflow.StatusCompleted)
	wantStatus(t, e, "parent", workflow.StatusWaiting)

	c.Add(time.Hour)
	tick(t, e)
	wantOutput(t, e, "parent", "42")
}

func TestAwaitFailedChild(t *testing.T) {
	c := &clock{now: t0}
	var childErr *workflow.ChildError
	e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
		"parent": func(r *workflow.Run) error {
			if err := r.Start("broken", "kid", nil); err != nil {
				return err
			}
			_, err := workflow.Await[int](r, "kid")
			if errors.Is(err, workflow.ErrSuspended) {
				return err
			}
			if !errors.As(err, &childErr) {
				return fmt.Errorf("Await = %v, want a ChildError", err)
			}
			return r.SetOutput("carried on")
		},
		"broken": func(r *workflow.Run) error {
			return r.Do("parse", func(context.Context) error {
				return workflow.Fatal(errors.New("bad input"))
			})
		},
	})
	start(t, e, "parent", "parent", nil)
	tick(t, e)

	wantStatus(t, e, "kid", workflow.StatusFailed)
	wantOutput(t, e, "parent", `"carried on"`)
	if childErr.ID != "kid" || childErr.Status != workflow.StatusFailed {
		t.Errorf("ChildError = %+v, want kid, failed", childErr)
	}
	if msg := childErr.Error(); !strings.Contains(msg, "kid") ||
		!strings.Contains(msg, "bad input") {
		t.Errorf("ChildError = %q, want it to name the child and its failure", msg)
	}
}

func TestStartChildIsSafeToRepeat(t *testing.T) {
	c := &clock{now: t0}
	kidSteps := 0
	e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
		"parent": func(r *workflow.Run) error {
			if err := r.Start("kid", "kid", nil); err != nil {
				return err
			}
			if err := r.Sleep("nap", time.Hour); err != nil {
				return err
			}
			return r.Await("kid")
		},
		"kid": func(r *workflow.Run) error {
			return r.Do("work", func(context.Context) error { kidSteps++; return nil })
		},
	})
	start(t, e, "parent", "parent", nil)
	tick(t, e)
	wantStatus(t, e, "kid", workflow.StatusCompleted)
	c.Add(time.Hour)
	tick(t, e) // the replay after the nap starts the child again

	wantStatus(t, e, "parent", workflow.StatusCompleted)
	if kidSteps != 1 {
		t.Errorf("the child's step ran %d times, want 1", kidSteps)
	}
	if runs, err := e.List(); err != nil || len(runs) != 2 {
		t.Errorf("List = %d runs, %v, want 2, nil", len(runs), err)
	}
}

func TestReplayedStartWritesNoChild(t *testing.T) {
	c := &clock{now: t0}
	store := newHookStore(t, t.TempDir())
	kids := []string{"kid-1", "kid-2", "kid-3"}
	e := newStoreEngine(t, store, c, map[string]workflow.Func{
		"parent": func(r *workflow.Run) error {
			for _, id := range kids {
				if err := r.Start("double", id, 1); err != nil {
					return err
				}
			}
			return r.Sleep("nap", time.Hour)
		},
		"double": double,
	})
	start(t, e, "parent", "parent", nil)
	advance(t, e, "parent", workflow.StatusWaiting)
	c.Add(time.Hour)
	store.counts()
	advance(t, e, "parent", workflow.StatusCompleted)
	_, saves := store.counts()
	for _, id := range kids {
		if saves[id] != 0 {
			t.Errorf("the replay saved %s %d times, want 0", id, saves[id])
		}
	}
}

func TestChildErrors(t *testing.T) {
	c := &clock{now: t0}
	noop := func(*workflow.Run) error { return nil }
	e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
		"noop":     noop,
		"takeover": func(r *workflow.Run) error { return r.Start("noop", "stranger", nil) },
		"await":    func(r *workflow.Run) error { return r.Await("stranger") },
		"bad-id":   func(r *workflow.Run) error { return r.Start("noop", "Kid", nil) },
		"bad-wait": func(r *workflow.Run) error { return r.Await("Kid") },
		"typo":     func(r *workflow.Run) error { return r.Await("never-started") },
	})
	start(t, e, "noop", "stranger", nil)
	for _, id := range []string{"takeover", "await", "bad-id", "bad-wait", "typo"} {
		start(t, e, id, id, nil)
	}
	tick(t, e) // a store fault would fail Tick and leave a run running

	if in := info(t, e, "takeover"); in.Status != workflow.StatusFailed ||
		!strings.Contains(in.Error, "not a noop child") {
		t.Errorf(
			"Start over another run's id = %q, %q, want failed, not a child",
			in.Status,
			in.Error,
		)
	}
	if in := info(t, e, "await"); in.Status != workflow.StatusFailed ||
		!strings.Contains(in.Error, "not a child") {
		t.Errorf("Await of another run = %q, %q, want failed, not a child", in.Status, in.Error)
	}
	for _, id := range []string{"bad-id", "bad-wait"} {
		if in := info(t, e, id); in.Status != workflow.StatusFailed ||
			!strings.Contains(in.Error, "not valid") {
			t.Errorf(
				"run %s with a bad child id = %q, %q, want failed, not valid",
				id,
				in.Status,
				in.Error,
			)
		}
	}
	if in := info(t, e, "typo"); in.Status != workflow.StatusFailed ||
		!strings.Contains(in.Error, "never started") {
		t.Errorf("Await of an id never started = %q, %q, want failed, never started",
			in.Status, in.Error)
	}
}

func TestAwaitOfAnIDNeverStartedCanBeHandled(t *testing.T) {
	e := newEngine(t, t.TempDir(), &clock{now: t0}, map[string]workflow.Func{
		"parent": func(r *workflow.Run) error {
			err := r.Await("never-started")
			if errors.Is(err, workflow.ErrNotFound) {
				return r.SetOutput("handled")
			}
			return err
		},
	})
	start(t, e, "parent", "parent", nil)
	tick(t, e)
	wantOutput(t, e, "parent", `"handled"`)
}

func TestCancelCancelsChildren(t *testing.T) {
	c := &clock{now: t0}
	e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
		"root": func(r *workflow.Run) error {
			if err := r.Start("mid", "mid", nil); err != nil {
				return err
			}
			if err := r.Start("quick", "quick", nil); err != nil {
				return err
			}
			if err := r.Await("quick"); err != nil {
				return err
			}
			return r.Await("mid")
		},
		"mid": func(r *workflow.Run) error {
			if err := r.Start("leaf", "leaf", nil); err != nil {
				return err
			}
			return r.Await("leaf")
		},
		"leaf": func(r *workflow.Run) error {
			_, _, err := workflow.WaitFor[string](r, "never", 0)
			return err
		},
		"quick": func(*workflow.Run) error { return nil },
	})
	start(t, e, "root", "root", nil)
	tick(t, e)
	for _, id := range []string{"root", "mid", "leaf"} {
		wantStatus(t, e, id, workflow.StatusWaiting)
	}

	if err := e.Cancel("root", "stop"); err != nil {
		t.Fatal(err)
	}
	tick(t, e)
	for _, id := range []string{"root", "mid", "leaf"} {
		if in := info(t, e, id); in.Status != workflow.StatusCancelled || in.Error != "stop" {
			t.Errorf("run %q = %q, %q, want cancelled, stop", id, in.Status, in.Error)
		}
	}
	wantStatus(t, e, "quick", workflow.StatusCompleted)
}

func TestTickAdvancesRunsInParallel(t *testing.T) {
	c := &clock{now: t0}
	var mu sync.Mutex
	inside := 0
	both := make(chan struct{})
	work := func(r *workflow.Run) error {
		return r.Do("work", func(ctx context.Context) error {
			mu.Lock()
			if inside++; inside == 2 {
				close(both)
			}
			mu.Unlock()
			select {
			case <-both:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}
	cfg := workflow.Config{Now: c.Now, Workers: 2}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{"work": work})
	start(t, e, "work", "run-1", nil)
	start(t, e, "work", "run-2", nil)

	// With one worker the first step would wait for the second until ctx ends.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := e.Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	wantStatus(t, e, "run-1", workflow.StatusCompleted)
	wantStatus(t, e, "run-2", workflow.StatusCompleted)
}

// chain returns a workflow that starts a child of next, when next is not
// empty, and outputs the child's output followed by name.
func chain(name, next string) workflow.Func {
	return func(r *workflow.Run) error {
		got := ""
		if next != "" {
			if err := r.Start(next, next, nil); err != nil {
				return err
			}
			out, err := workflow.Await[string](r, next)
			if err != nil {
				return err
			}
			got = out
		}
		return r.SetOutput(got + name)
	}
}

func TestGrandchildChainEndsInOneTick(t *testing.T) {
	c := &clock{now: t0}
	e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
		"a": chain("a", "b"),
		"b": chain("b", "c"),
		"c": chain("c", ""),
	})
	start(t, e, "a", "a", nil)
	if next := tick(t, e); !next.IsZero() {
		t.Errorf("Tick = %v, want zero", next)
	}
	wantOutput(t, e, "a", `"cba"`)
	if in := info(t, e, "c"); in.Parent != "b" {
		t.Errorf("c's parent = %q, want b", in.Parent)
	}
}

func TestRestartFinishesParentOfHalfDoneChildren(t *testing.T) {
	dir := t.TempDir()
	c := &clock{now: t0}
	flows := map[string]workflow.Func{
		"parent": func(r *workflow.Run) error {
			if err := r.Start("double", "fast", 1); err != nil {
				return err
			}
			if err := r.Start("slow", "slow", 2); err != nil {
				return err
			}
			fast, err := workflow.Await[int](r, "fast")
			if err != nil {
				return err
			}
			slow, err := workflow.Await[int](r, "slow")
			if err != nil {
				return err
			}
			return r.SetOutput([]int{fast, slow})
		},
		"double": double,
		"slow": func(r *workflow.Run) error {
			if err := r.Sleep("nap", time.Hour); err != nil {
				return err
			}
			return double(r)
		},
	}
	first := newEngine(t, dir, c, flows)
	start(t, first, "parent", "parent", nil)
	tick(t, first)
	wantStatus(t, first, "fast", workflow.StatusCompleted)
	wantStatus(t, first, "slow", workflow.StatusWaiting)
	wantStatus(t, first, "parent", workflow.StatusWaiting)

	c.Add(time.Hour)
	second := newEngine(t, dir, c, flows)
	tick(t, second)
	wantOutput(t, second, "parent", "[2,4]")
}
