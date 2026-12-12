package workflow_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
)

// outerOnce is a workflow of one step, outer, tried once, whose function
// counts its calls and runs inner, as code with a step nested in it would.
func outerOnce(calls *atomic.Int32, inner func(r *workflow.Run) error) workflow.Func {
	return func(r *workflow.Run) error {
		return r.Do("outer", func(context.Context) error {
			calls.Add(1)
			return inner(r)
		}, workflow.Retry{Tries: 1})
	}
}

// waitsForGo waits for a value named go.
func waitsForGo(r *workflow.Run) error {
	_, _, err := workflow.WaitFor[string](r, "go", 0)
	return err
}

func TestNestedSuspensionUsesUpNoTry(t *testing.T) {
	innerFails := 0
	cases := []struct {
		name    string
		inner   func(r *workflow.Run) error
		release func(t *testing.T, e *workflow.Engine, c *clock) // ends the inner wait
	}{
		{
			name:    "a sleep",
			inner:   func(r *workflow.Run) error { return r.Sleep("nap", time.Minute) },
			release: func(_ *testing.T, _ *workflow.Engine, c *clock) { c.Add(time.Minute) },
		},
		{
			name:  "a wait for a value",
			inner: waitsForGo,
			release: func(t *testing.T, e *workflow.Engine, _ *clock) {
				resume(t, e, "run-1", "go", "now")
			},
		},
		{
			name: "a step waiting for its retry",
			inner: func(r *workflow.Run) error {
				return r.Do("inner", func(context.Context) error {
					if innerFails++; innerFails == 1 {
						return errors.New("down")
					}
					return nil
				}, workflow.Retry{Tries: 2, Backoff: []time.Duration{time.Second}})
			},
			release: func(_ *testing.T, _ *workflow.Engine, c *clock) { c.Add(time.Second) },
		},
		{
			name: "an await",
			inner: func(r *workflow.Run) error {
				if err := r.Start("kid", "kid", nil); err != nil {
					return err
				}
				return r.Await("kid")
			},
			release: func(t *testing.T, e *workflow.Engine, _ *clock) {
				resume(t, e, "kid", "go", "now")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &clock{now: t0}
			var calls atomic.Int32
			e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
				"outer": outerOnce(&calls, tc.inner),
				"kid":   waitsForGo,
			})
			start(t, e, "outer", "run-1", nil)
			tick(t, e)
			if in := info(t, e, "run-1"); in.Status != workflow.StatusWaiting {
				t.Fatalf(
					"run held by a wait inside its step = %q, %q, want waiting",
					in.Status,
					in.Error,
				)
			}
			tc.release(t, e, c)
			tick(t, e)
			if in := info(t, e, "run-1"); in.Status != workflow.StatusCompleted {
				t.Fatalf("run after the inner wait = %q, %q, want completed", in.Status, in.Error)
			}
			if calls.Load() < 2 {
				t.Errorf(
					"the outer step's function ran %d times, want it called again",
					calls.Load(),
				)
			}
		})
	}
}

func TestNestedGateHoldUsesUpNoTry(t *testing.T) {
	c := &clock{now: t0}
	g := &gate{}
	ask := func(try workflow.Try) (time.Time, string) {
		until, reason := g.ask(try)
		if try.Step != "inner" {
			return time.Time{}, ""
		}
		return until, reason
	}
	var innerCalls atomic.Int32
	e := newEngineConfig(t, t.TempDir(), workflow.Config{Now: c.Now, Gate: ask},
		map[string]workflow.Func{
			"demo": func(r *workflow.Run) error {
				return r.Do("outer", func(context.Context) error {
					return r.Do("inner", func(context.Context) error {
						innerCalls.Add(1)
						return nil
					})
				}, workflow.Retry{Tries: 2, Backoff: []time.Duration{time.Second}})
			},
		})
	start(t, e, "demo", "demo.1", nil)
	for i := range 2 {
		until := t0.Add(time.Duration(i+1) * time.Hour)
		g.hold(until, "full")
		advance(t, e, "demo.1", workflow.StatusWaiting)
		if in := info(t, e, "demo.1"); !in.WakeAt.Equal(until) || in.Held != "full" {
			t.Fatalf("hold %d: wake %v, held %q, want the gate's %v and reason",
				i+1, in.WakeAt, in.Held, until)
		}
		c.Add(time.Hour)
	}
	g.open()
	advance(t, e, "demo.1", workflow.StatusCompleted)
	if innerCalls.Load() != 1 {
		t.Errorf("the inner step ran %d times, want 1", innerCalls.Load())
	}
	var asked []string
	for _, try := range g.asked {
		asked = append(asked, try.Step)
	}
	want := []string{"outer", "inner", "outer", "inner", "outer", "inner"}
	if !slices.Equal(asked, want) || !slices.Equal(g.attempts(), []int{1, 1, 1, 1, 1, 1}) {
		t.Errorf("the gate was asked about %v, attempts %v, want %v, each attempt 1",
			asked, g.attempts(), want)
	}
}

func TestNestedStoreFaultUsesUpNoTry(t *testing.T) {
	store := newHookStore(t, t.TempDir())
	var calls, innerCalls atomic.Int32
	e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{
		"demo": outerOnce(&calls, func(r *workflow.Run) error {
			return r.Do("inner", func(context.Context) error {
				if innerCalls.Add(1) == 1 {
					store.failNextSave("run-1") // the save of the inner result
				}
				return nil
			})
		}),
	})
	start(t, e, "demo", "run-1", nil)
	if status, err := e.Advance(context.Background(), "run-1"); err == nil ||
		status != workflow.StatusRunning {
		t.Fatalf("Advance with a failed save = %q, %v, want running and the error", status, err)
	}
	advance(t, e, "run-1", workflow.StatusCompleted)
	if calls.Load() != 2 || innerCalls.Load() != 1 {
		t.Errorf("outer ran %d times, inner %d, want 2 and 1", calls.Load(), innerCalls.Load())
	}
}

func TestNestedAttempt(t *testing.T) {
	c := &clock{now: t0}
	var outer, inner, after []int
	retry := workflow.Retry{Tries: 2, Backoff: []time.Duration{time.Second}}
	e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
		"demo": func(r *workflow.Run) error {
			return r.Do("outer", func(context.Context) error {
				outer = append(outer, r.Attempt())
				err := r.Do("inner", func(context.Context) error {
					if inner = append(inner, r.Attempt()); len(inner) == 1 {
						return errors.New("inner down")
					}
					return nil
				}, retry)
				if err != nil {
					return err
				}
				if after = append(after, r.Attempt()); len(after) == 1 {
					return errors.New("outer down")
				}
				return nil
			}, retry)
		},
	})
	start(t, e, "demo", "demo.1", nil)
	for range 3 {
		tick(t, e)
		c.Add(time.Second)
	}
	wantStatus(t, e, "demo.1", workflow.StatusCompleted)
	if !slices.Equal(outer, []int{1, 1, 2}) || !slices.Equal(inner, []int{1, 2}) ||
		!slices.Equal(after, []int{1, 2}) {
		t.Errorf("Attempt in outer %v, in inner %v, in outer after inner %v, "+
			"want [1 1 2], [1 2], [1 2]", outer, inner, after)
	}
}
