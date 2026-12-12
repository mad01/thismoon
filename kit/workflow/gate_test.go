package workflow_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
)

// gate is a Config.Gate that notes each try it is asked about and holds
// every try while until is set.
type gate struct {
	mu     sync.Mutex
	asked  []workflow.Try
	until  time.Time
	reason string
}

func (g *gate) ask(try workflow.Try) (time.Time, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, try)
	return g.until, g.reason
}

func (g *gate) hold(until time.Time, reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.until, g.reason = until, reason
}

func (g *gate) open() { g.hold(time.Time{}, "") }

// attempts returns the Attempt of each try the gate was asked about.
func (g *gate) attempts() []int {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []int
	for _, try := range g.asked {
		out = append(out, try.Attempt)
	}
	return out
}

func wantAttempts(t *testing.T, g *gate, want ...int) {
	t.Helper()
	if got := g.attempts(); !slices.Equal(got, want) {
		t.Fatalf("the gate was asked about attempts %v, want %v", got, want)
	}
}

func newGateEngine(
	t *testing.T, dir string, c *clock, g *gate, flows map[string]workflow.Func,
) *workflow.Engine {
	t.Helper()
	return newEngineConfig(t, dir, workflow.Config{Now: c.Now, Gate: g.ask}, flows)
}

// counted is a workflow of one step, work, that counts its calls and
// fails with fail while fail is not nil.
func counted(calls *atomic.Int32, fail error, retry workflow.Retry) workflow.Func {
	return func(r *workflow.Run) error {
		return r.Do("work", func(context.Context) error {
			calls.Add(1)
			return fail
		}, retry)
	}
}

func TestGateHoldsUntilItsTime(t *testing.T) {
	c := &clock{now: t0}
	g := &gate{}
	var calls atomic.Int32
	e := newGateEngine(t, t.TempDir(), c, g, map[string]workflow.Func{
		"demo": counted(&calls, nil, workflow.Retry{}),
	})
	until := t0.Add(time.Hour)
	g.hold(until, "limit demo: 40 tries per 24h")
	start(t, e, "demo", "demo.1", nil)

	advance(t, e, "demo.1", workflow.StatusWaiting)
	in := info(t, e, "demo.1")
	if !in.WakeAt.Equal(until) || in.Held != "limit demo: 40 tries per 24h" {
		t.Fatalf(
			"held run: wake %v, held %q, want %v and the gate's reason",
			in.WakeAt,
			in.Held,
			until,
		)
	}
	if calls.Load() != 0 {
		t.Fatalf("the step ran %d times while held, want 0", calls.Load())
	}

	c.Add(time.Hour - time.Second)
	if next := tick(t, e); !next.Equal(until) {
		t.Fatalf("Tick before the hold ends = %v, want %v", next, until)
	}
	wantAttempts(t, g, 1) // not due, so not asked again
	if calls.Load() != 0 {
		t.Fatalf("the step ran %d times before the hold ended, want 0", calls.Load())
	}

	g.open()
	c.Add(time.Second)
	tick(t, e)
	in = info(t, e, "demo.1")
	if in.Status != workflow.StatusCompleted || in.Held != "" || calls.Load() != 1 {
		t.Fatalf("after the hold: %q, held %q, %d calls, want completed, no hold, 1 call",
			in.Status, in.Held, calls.Load())
	}
	wantAttempts(t, g, 1, 1)
	if try := g.asked[0]; try != (workflow.Try{
		Run: "demo.1", Workflow: "demo", Step: "work", Attempt: 1,
	}) {
		t.Errorf("Try = %+v, want the run, workflow, step and attempt 1", try)
	}
}

func TestGateHoldWithNoReasonIsStillShown(t *testing.T) {
	c := &clock{now: t0}
	g := &gate{}
	var calls atomic.Int32
	e := newGateEngine(t, t.TempDir(), c, g, map[string]workflow.Func{
		"demo": counted(&calls, nil, workflow.Retry{}),
	})
	g.hold(t0.Add(time.Minute), "")
	start(t, e, "demo", "demo.1", nil)
	advance(t, e, "demo.1", workflow.StatusWaiting)
	if held := info(t, e, "demo.1").Held; held == "" {
		t.Error("a hold with no reason left Held empty")
	}
}

func TestGateUntilThatHasPassedIsDueAtOnce(t *testing.T) {
	c := &clock{now: t0}
	var asked atomic.Int32
	ask := func(workflow.Try) (time.Time, string) {
		if asked.Add(1) == 1 {
			return t0.Add(-time.Second), "late"
		}
		return time.Time{}, ""
	}
	var calls atomic.Int32
	e := newEngineConfig(t, t.TempDir(), workflow.Config{Now: c.Now, Gate: ask},
		map[string]workflow.Func{"demo": counted(&calls, nil, workflow.Retry{})})
	start(t, e, "demo", "demo.1", nil)
	tick(t, e)
	wantStatus(t, e, "demo.1", workflow.StatusCompleted)
	if asked.Load() != 2 || calls.Load() != 1 {
		t.Errorf("asked %d times, %d calls, want 2 and 1 in one Tick", asked.Load(), calls.Load())
	}
}

func TestGateIsAskedOncePerTry(t *testing.T) {
	t.Run("not for a finished step on replay", func(t *testing.T) {
		c := &clock{now: t0}
		g := &gate{}
		var calls atomic.Int32
		e := newGateEngine(t, t.TempDir(), c, g, map[string]workflow.Func{
			"demo": func(r *workflow.Run) error {
				if err := counted(&calls, nil, workflow.Retry{})(r); err != nil {
					return err
				}
				return r.Sleep("nap", time.Minute)
			},
		})
		start(t, e, "demo", "demo.1", nil)
		advance(t, e, "demo.1", workflow.StatusWaiting)
		c.Add(time.Minute)
		advance(t, e, "demo.1", workflow.StatusCompleted)
		wantAttempts(t, g, 1)
	})

	t.Run("once per try, numbered, and not before the retry time", func(t *testing.T) {
		c := &clock{now: t0}
		g := &gate{}
		var calls atomic.Int32
		retry := workflow.Retry{Tries: 3, Backoff: []time.Duration{10 * time.Second}}
		e := newGateEngine(t, t.TempDir(), c, g, map[string]workflow.Func{
			"demo": counted(&calls, errors.New("down"), retry),
		})
		start(t, e, "demo", "demo.1", nil)
		advance(t, e, "demo.1", workflow.StatusWaiting)
		c.Add(5 * time.Second)
		tick(t, e)
		wantAttempts(t, g, 1)
		c.Add(5 * time.Second)
		tick(t, e)
		c.Add(10 * time.Second)
		tick(t, e)
		wantStatus(t, e, "demo.1", workflow.StatusFailed)
		wantAttempts(t, g, 1, 2, 3)
		if calls.Load() != 3 {
			t.Errorf("the step ran %d times, want 3", calls.Load())
		}
	})

	t.Run("not when a replay reaches a step before its retry time", func(t *testing.T) {
		// A clock that steps back across a restart is the way a replay
		// reaches a step whose retry time has not come.
		dir := t.TempDir()
		c := &clock{now: t0}
		g := &gate{}
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		var calls atomic.Int32
		flows := map[string]workflow.Func{
			"demo": func(r *workflow.Run) error {
				return r.Do("work", func(ctx context.Context) error {
					if calls.Add(1) == 2 {
						stop() // the process goes away mid-try
						return ctx.Err()
					}
					return errors.New("down")
				}, workflow.Retry{Tries: 3, Backoff: []time.Duration{10 * time.Second}})
			},
		}
		dying := newGateEngine(t, dir, c, g, flows)
		start(t, dying, "demo", "demo.1", nil)
		advance(t, dying, "demo.1", workflow.StatusWaiting)
		c.Add(10 * time.Second)
		if _, err := dying.Advance(ctx, "demo.1"); err == nil {
			t.Fatal("interrupted Advance returned no error")
		}
		wantAttempts(t, g, 1, 2)

		c.Add(-20 * time.Second)
		restarted := newGateEngine(t, dir, c, g, flows)
		advance(t, restarted, "demo.1", workflow.StatusWaiting)
		wantAttempts(t, g, 1, 2)
		if calls.Load() != 2 {
			t.Errorf("the step ran %d times, want 2", calls.Load())
		}
	})
}

func TestGateHoldUsesUpNoTry(t *testing.T) {
	c := &clock{now: t0}
	g := &gate{}
	var calls atomic.Int32
	retry := workflow.Retry{Tries: 3, Backoff: []time.Duration{10 * time.Second}}
	e := newGateEngine(t, t.TempDir(), c, g, map[string]workflow.Func{
		"demo": counted(&calls, errors.New("down"), retry),
	})
	start(t, e, "demo", "demo.1", nil)

	g.hold(t0.Add(time.Minute), "full")
	advance(t, e, "demo.1", workflow.StatusWaiting)
	g.hold(t0.Add(2*time.Minute), "full")
	c.Add(time.Minute)
	tick(t, e)
	g.open()
	c.Add(time.Minute)
	tick(t, e) // try 1 fails
	if wake := info(t, e, "demo.1").WakeAt; !wake.Equal(c.Now().Add(10 * time.Second)) {
		t.Fatalf("retry at %v, want the backoff from now, %v", wake, c.Now().Add(10*time.Second))
	}

	g.hold(c.Now().Add(time.Hour), "full")
	c.Add(10 * time.Second)
	tick(t, e) // try 2 held
	g.open()
	c.Add(time.Hour)
	tick(t, e) // try 2 fails
	c.Add(10 * time.Second)
	tick(t, e) // try 3 fails

	in := info(t, e, "demo.1")
	if in.Status != workflow.StatusFailed || calls.Load() != int32(retry.Tries) {
		t.Fatalf(
			"status %q after %d calls, want failed after %d",
			in.Status,
			calls.Load(),
			retry.Tries,
		)
	}
	wantAttempts(t, g, 1, 1, 1, 2, 2, 3)
}

func TestGateIsAskedAgainAfterACrash(t *testing.T) {
	dir := t.TempDir()
	c := &clock{now: t0}
	g := &gate{}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var calls atomic.Int32
	flows := map[string]workflow.Func{
		"demo": func(r *workflow.Run) error {
			return r.Do("work", func(ctx context.Context) error {
				if calls.Add(1) == 1 {
					stop() // the process goes away mid-try
					return ctx.Err()
				}
				return nil
			})
		},
	}
	dying := newGateEngine(t, dir, c, g, flows)
	start(t, dying, "demo", "demo.1", nil)
	if status, err := dying.Advance(ctx, "demo.1"); err == nil ||
		status != workflow.StatusRunning {
		t.Fatalf("interrupted Advance = %q, %v, want running and an error", status, err)
	}

	restarted := newGateEngine(t, dir, c, g, flows)
	tick(t, restarted)
	wantStatus(t, restarted, "demo.1", workflow.StatusCompleted)
	wantAttempts(t, g, 1, 1)
}

func TestHeldIsCleared(t *testing.T) {
	cases := []struct {
		name string
		then func(r *workflow.Run) error // what the run does after its held step
		fail error                       // what the held step returns
		want workflow.Status
	}{
		{
			name: "when the run sleeps",
			then: func(r *workflow.Run) error { return r.Sleep("nap", time.Hour) },
			want: workflow.StatusWaiting,
		},
		{
			name: "when the run waits for a value",
			then: func(r *workflow.Run) error {
				_, _, err := workflow.WaitFor[bool](r, "ok", 0)
				return err
			},
			want: workflow.StatusWaiting,
		},
		{
			name: "when the step waits for its retry",
			then: func(*workflow.Run) error { return nil },
			fail: errors.New("down"),
			want: workflow.StatusWaiting,
		},
		{
			name: "when the run fails",
			then: func(*workflow.Run) error { return errors.New("bad") },
			want: workflow.StatusFailed,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &clock{now: t0}
			g := &gate{}
			e := newGateEngine(t, t.TempDir(), c, g, map[string]workflow.Func{
				"demo": func(r *workflow.Run) error {
					if err := r.Do("work", func(context.Context) error { return tc.fail }); err != nil {
						return err
					}
					return tc.then(r)
				},
			})
			g.hold(t0.Add(time.Minute), "full")
			start(t, e, "demo", "demo.1", nil)
			advance(t, e, "demo.1", workflow.StatusWaiting)
			g.open()
			c.Add(time.Minute)
			advance(t, e, "demo.1", tc.want)
			if held := info(t, e, "demo.1").Held; held != "" {
				t.Errorf("Held = %q, want it cleared", held)
			}
		})
	}

	t.Run("when the run is cancelled", func(t *testing.T) {
		c := &clock{now: t0}
		g := &gate{}
		var calls atomic.Int32
		e := newGateEngine(t, t.TempDir(), c, g, map[string]workflow.Func{
			"demo": counted(&calls, nil, workflow.Retry{}),
		})
		g.hold(t0.Add(time.Minute), "full")
		start(t, e, "demo", "demo.1", nil)
		advance(t, e, "demo.1", workflow.StatusWaiting)
		if err := e.Cancel("demo.1", "stop"); err != nil {
			t.Fatal(err)
		}
		if in := info(t, e, "demo.1"); in.Status != workflow.StatusCancelled || in.Held != "" {
			t.Errorf("cancelled run: %q, held %q, want cancelled, no hold", in.Status, in.Held)
		}
	})
}

func TestHeldSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	c := &clock{now: t0}
	g := &gate{}
	var calls atomic.Int32
	flows := map[string]workflow.Func{"demo": counted(&calls, nil, workflow.Retry{})}
	first := newGateEngine(t, dir, c, g, flows)
	g.hold(t0.Add(time.Hour), "full")
	start(t, first, "demo", "demo.1", nil)
	advance(t, first, "demo.1", workflow.StatusWaiting)

	restarted := newEngine(t, dir, c, flows)
	in := info(t, restarted, "demo.1")
	if in.Status != workflow.StatusWaiting || in.Held != "full" ||
		!in.WakeAt.Equal(t0.Add(time.Hour)) {
		t.Errorf("after a restart: %q, held %q, wake %v, want waiting, full, %v",
			in.Status, in.Held, in.WakeAt, t0.Add(time.Hour))
	}
}

func TestGateAttemptIsSeenByTheStep(t *testing.T) {
	c := &clock{now: t0}
	var seen []int
	outside := -1
	e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
		"demo": func(r *workflow.Run) error {
			outside = r.Attempt()
			return r.Do("work", func(context.Context) error {
				seen = append(seen, r.Attempt())
				return errors.New("down")
			}, workflow.Retry{Tries: 3, Backoff: []time.Duration{time.Second}})
		},
	})
	start(t, e, "demo", "demo.1", nil)
	for range 3 {
		tick(t, e)
		c.Add(time.Second)
	}
	if !slices.Equal(seen, []int{1, 2, 3}) || outside != 0 {
		t.Errorf("Attempt in the step = %v, outside = %d, want [1 2 3] and 0", seen, outside)
	}
}

func TestGateMayReadTheEngine(t *testing.T) {
	c := &clock{now: t0}
	var e *workflow.Engine
	var seen workflow.Status
	ask := func(try workflow.Try) (time.Time, string) {
		in, _, err := e.Find(try.Run)
		if _, lerr := e.List(); err != nil || lerr != nil {
			return t0.Add(time.Hour), "read failed"
		}
		seen = in.Status
		return time.Time{}, ""
	}
	var calls atomic.Int32
	e = newEngineConfig(t, t.TempDir(), workflow.Config{Now: c.Now, Gate: ask},
		map[string]workflow.Func{"demo": counted(&calls, nil, workflow.Retry{})})
	start(t, e, "demo", "demo.1", nil)
	advance(t, e, "demo.1", workflow.StatusCompleted)
	if seen != workflow.StatusRunning {
		t.Errorf("the gate saw the run %q, want running", seen)
	}
}

func TestGateAcrossWorkers(t *testing.T) {
	const runs, allowed = 24, 5
	c := &clock{now: t0}
	var mu sync.Mutex
	used := 0
	ask := func(workflow.Try) (time.Time, string) {
		mu.Lock()
		defer mu.Unlock()
		if used == allowed {
			return t0.Add(time.Hour), "limit demo: 5 tries per 1h"
		}
		used++
		return time.Time{}, ""
	}
	var calls atomic.Int32
	e := newEngineConfig(t, t.TempDir(), workflow.Config{Now: c.Now, Workers: 8, Gate: ask},
		map[string]workflow.Func{"demo": counted(&calls, nil, workflow.Retry{})})
	for i := range runs {
		start(t, e, "demo", fmt.Sprintf("demo.%02d", i), nil)
	}
	tick(t, e)
	if calls.Load() != allowed {
		t.Fatalf("%d tries ran, want %d", calls.Load(), allowed)
	}
	list, err := e.List()
	if err != nil {
		t.Fatal(err)
	}
	completed, held := 0, 0
	for _, in := range list {
		switch {
		case in.Status == workflow.StatusCompleted && in.Held == "":
			completed++
		case in.Status == workflow.StatusWaiting && strings.HasPrefix(in.Held, "limit demo"):
			held++
		}
	}
	if completed != allowed || held != runs-allowed {
		t.Errorf("%d completed and %d held, want %d and %d", completed, held, allowed, runs-allowed)
	}
}

func TestGateHeldInThePastEndsTick(t *testing.T) {
	c := &clock{now: t0}
	var asked atomic.Int32
	ask := func(workflow.Try) (time.Time, string) { // its clock runs behind
		asked.Add(1)
		return c.Now().Add(-time.Second), "behind"
	}
	var calls atomic.Int32
	e := newEngineConfig(t, t.TempDir(), workflow.Config{Now: c.Now, Gate: ask},
		map[string]workflow.Func{"demo": counted(&calls, nil, workflow.Retry{})})
	start(t, e, "demo", "demo.1", nil)

	type result struct {
		next time.Time
		err  error
	}
	done := make(chan result, 1)
	go func() {
		next, err := e.Tick(context.Background())
		done <- result{next, err}
	}()
	var res result
	select {
	case res = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Tick did not return: it spins on a run the gate holds in the past")
	}
	if res.err != nil || !res.next.Equal(t0.Add(time.Second)) {
		t.Errorf("Tick = %v, %v, want %v, nil", res.next, res.err, t0.Add(time.Second))
	}
	if asked.Load() != 2 || calls.Load() != 0 {
		t.Errorf("the gate was asked %d times and the step ran %d times, want 2 and 0",
			asked.Load(), calls.Load())
	}
	if in := info(t, e, "demo.1"); in.Status != workflow.StatusWaiting || in.Held != "behind" {
		t.Errorf("run = %q, held %q, want waiting, behind", in.Status, in.Held)
	}
}

func TestGateThatPanicsHoldsTheRun(t *testing.T) {
	c := &clock{now: t0}
	var broken atomic.Bool
	broken.Store(true)
	ask := func(workflow.Try) (time.Time, string) {
		if broken.Load() {
			panic("limiter bug")
		}
		return time.Time{}, ""
	}
	var calls atomic.Int32
	e := newEngineConfig(t, t.TempDir(), workflow.Config{Now: c.Now, Gate: ask},
		map[string]workflow.Func{"demo": counted(&calls, nil, workflow.Retry{})})
	start(t, e, "demo", "demo.1", nil)
	advance(t, e, "demo.1", workflow.StatusWaiting)
	in := info(t, e, "demo.1")
	if !strings.Contains(in.Held, "limiter bug") || !in.WakeAt.Equal(t0.Add(time.Minute)) {
		t.Errorf(
			"held %q until %v, want the panic until %v",
			in.Held,
			in.WakeAt,
			t0.Add(time.Minute),
		)
	}

	broken.Store(false)
	c.Add(time.Minute)
	tick(t, e)
	if wantStatus(t, e, "demo.1", workflow.StatusCompleted); calls.Load() != 1 {
		t.Errorf("the step ran %d times, want 1", calls.Load())
	}
}
