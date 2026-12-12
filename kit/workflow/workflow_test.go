package workflow_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// clock is a settable clock, safe to read from an advance's goroutine.
// Its alarms ring when Add moves it to their time.
type clock struct {
	mu     sync.Mutex
	now    time.Time
	alarms []*clockAlarm // set, and not rung or stopped
	set    int           // alarms set so far
}

type clockAlarm struct {
	at   time.Time
	ring chan struct{}
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.alarms = slices.DeleteFunc(c.alarms, func(a *clockAlarm) bool {
		if c.now.Before(a.at) {
			return false
		}
		close(a.ring)
		return true
	})
}

// Alarm is a Config.Alarm on the clock: it rings once Add moves the clock
// to at, or at once when the clock is there.
func (c *clock) Alarm(at time.Time) (<-chan struct{}, func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.set++
	a := &clockAlarm{at: at, ring: make(chan struct{})}
	if !c.now.Before(at) {
		close(a.ring)
		return a.ring, func() {}
	}
	c.alarms = append(c.alarms, a)
	return a.ring, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.alarms = slices.DeleteFunc(c.alarms, func(x *clockAlarm) bool { return x == a })
	}
}

// pending returns the times of the alarms set and not rung or stopped.
func (c *clock) pending() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	var at []time.Time
	for _, a := range c.alarms {
		at = append(at, a.at)
	}
	return at
}

// alarmsSet returns how many alarms were set so far.
func (c *clock) alarmsSet() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.set
}

func newEngine(
	t *testing.T,
	dir string,
	c *clock,
	flows map[string]workflow.Func,
) *workflow.Engine {
	t.Helper()
	return newEngineConfig(t, dir, workflow.Config{Now: c.Now}, flows)
}

func newEngineConfig(
	t *testing.T,
	dir string,
	cfg workflow.Config,
	flows map[string]workflow.Func,
) *workflow.Engine {
	t.Helper()
	store, err := workflow.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := workflow.New(store, cfg)
	for name, fn := range flows {
		if err := e.Register(name, fn); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func start(t *testing.T, e *workflow.Engine, name, id string, input any) {
	t.Helper()
	started, err := e.Start(name, id, input)
	if err != nil || !started {
		t.Fatalf("Start(%q, %q) = %v, %v, want true, nil", name, id, started, err)
	}
}

func advance(t *testing.T, e *workflow.Engine, id string, want workflow.Status) {
	t.Helper()
	got, err := e.Advance(context.Background(), id)
	if err != nil || got != want {
		t.Fatalf("Advance(%q) = %q, %v, want %q, nil", id, got, err, want)
	}
}

func tick(t *testing.T, e *workflow.Engine) time.Time {
	t.Helper()
	next, err := e.Tick(context.Background())
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	return next
}

func info(t *testing.T, e *workflow.Engine, id string) workflow.Info {
	t.Helper()
	in, ok, err := e.Find(id)
	if err != nil || !ok {
		t.Fatalf("Find(%q) = %v, %v, want true, nil", id, ok, err)
	}
	return in
}

func wantStatus(t *testing.T, e *workflow.Engine, id string, want workflow.Status) {
	t.Helper()
	if got := info(t, e, id).Status; got != want {
		t.Fatalf("status of %q = %q, want %q", id, got, want)
	}
}

func resume(t *testing.T, e *workflow.Engine, id, name string, value any) {
	t.Helper()
	if err := e.Resume(id, name, value); err != nil {
		t.Fatalf("Resume(%q, %q) = %v, want nil", id, name, err)
	}
}

func TestFinishedStepRunsOnce(t *testing.T) {
	c := &clock{now: t0}
	calls := 0
	var got []int
	e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
		"count": func(r *workflow.Run) error {
			n, err := workflow.Step(r, "count", func(context.Context) (int, error) {
				calls++
				return 41 + calls, nil
			})
			if err != nil {
				return err
			}
			got = append(got, n)
			return r.Sleep("nap", time.Minute)
		},
	})
	start(t, e, "count", "run-1", nil)
	advance(t, e, "run-1", workflow.StatusWaiting)
	c.Add(time.Minute)
	advance(t, e, "run-1", workflow.StatusCompleted)

	if calls != 1 {
		t.Errorf("step ran %d times, want 1", calls)
	}
	if len(got) != 2 || got[0] != 42 || got[1] != 42 {
		t.Errorf("step results = %v, want [42 42]", got)
	}
}

func TestRestartCarriesOnWaitingRun(t *testing.T) {
	dir := t.TempDir()
	c := &clock{now: t0}
	var before, after int
	var greeting string
	flows := map[string]workflow.Func{
		"greet": func(r *workflow.Run) error {
			var name string
			if err := r.Input(&name); err != nil {
				return err
			}
			if err := r.Do("before", func(context.Context) error { before++; return nil }); err != nil {
				return err
			}
			if err := r.Sleep("wait", time.Hour); err != nil {
				return err
			}
			return r.Do("after", func(context.Context) error {
				after++
				greeting = "hello " + name
				return nil
			})
		},
	}
	first := newEngine(t, dir, c, flows)
	start(t, first, "greet", "run-1", "ana")
	advance(t, first, "run-1", workflow.StatusWaiting)

	c.Add(time.Hour)
	second := newEngine(t, dir, c, flows)
	tick(t, second)

	wantStatus(t, second, "run-1", workflow.StatusCompleted)
	if before != 1 || after != 1 {
		t.Errorf("before ran %d times, after %d, want 1 and 1", before, after)
	}
	if greeting != "hello ana" {
		t.Errorf("greeting = %q, want %q", greeting, "hello ana")
	}
}

func TestSleep(t *testing.T) {
	c := &clock{now: t0}
	woke := false
	e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
		"nap": func(r *workflow.Run) error {
			if err := r.Sleep("nap", time.Hour); err != nil {
				return err
			}
			woke = true
			return nil
		},
	})
	start(t, e, "nap", "run-1", nil)
	if next := tick(t, e); !next.Equal(t0.Add(time.Hour)) {
		t.Fatalf("Tick = %v, want %v", next, t0.Add(time.Hour))
	}

	c.Add(59 * time.Minute)
	if next := tick(t, e); !next.Equal(t0.Add(time.Hour)) {
		t.Errorf("Tick before the wake time = %v, want %v", next, t0.Add(time.Hour))
	}
	wantStatus(t, e, "run-1", workflow.StatusWaiting)
	if woke {
		t.Fatal("the run went on before its wake time")
	}

	c.Add(time.Minute)
	if next := tick(t, e); !next.IsZero() {
		t.Errorf("Tick after the run completed = %v, want zero", next)
	}
	wantStatus(t, e, "run-1", workflow.StatusCompleted)
	if !woke {
		t.Error("the run did not go on after its wake time")
	}
}

type approval struct {
	By string `json:"by"`
}

// waiter returns a workflow that waits on name and records what it got.
func waiter(name string, timeout time.Duration, got *approval, ok *bool) workflow.Func {
	return func(r *workflow.Run) error {
		v, delivered, err := workflow.WaitFor[approval](r, name, timeout)
		if err != nil {
			return err
		}
		*got, *ok = v, delivered
		return nil
	}
}

// outputsValue waits on "approve" with no limit and outputs the value.
func outputsValue(r *workflow.Run) error {
	v, _, err := workflow.WaitFor[string](r, "approve", 0)
	if err != nil {
		return err
	}
	return r.SetOutput(v)
}

func TestWaitFor(t *testing.T) {
	t.Run("resume delivers a typed value", func(t *testing.T) {
		c := &clock{now: t0}
		var got approval
		var ok bool
		e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
			"approve": waiter("approve-1", 0, &got, &ok),
		})
		start(t, e, "approve", "run-1", nil)
		advance(t, e, "run-1", workflow.StatusWaiting)
		if in := info(t, e, "run-1"); in.Wait != "approve-1" || !in.WakeAt.IsZero() {
			t.Fatalf("waiting run wait, wake = %q, %v, want approve-1, zero", in.Wait, in.WakeAt)
		}

		resume(t, e, "run-1", "approve-1", approval{By: "ana"})
		tick(t, e)
		wantStatus(t, e, "run-1", workflow.StatusCompleted)
		if !ok || got.By != "ana" {
			t.Errorf("WaitFor = %+v, %v, want {By:ana}, true", got, ok)
		}
	})

	t.Run("timeout gives ok false", func(t *testing.T) {
		c := &clock{now: t0}
		got, ok := approval{By: "unset"}, true
		e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
			"approve": waiter("approve-2", time.Hour, &got, &ok),
		})
		start(t, e, "approve", "run-1", nil)
		if next := tick(t, e); !next.Equal(t0.Add(time.Hour)) {
			t.Fatalf("Tick = %v, want the deadline %v", next, t0.Add(time.Hour))
		}
		c.Add(time.Hour)
		tick(t, e)
		wantStatus(t, e, "run-1", workflow.StatusCompleted)
		if ok || got.By != "" {
			t.Errorf("WaitFor after the timeout = %+v, %v, want zero, false", got, ok)
		}
	})

	t.Run("each run gets the value sent to it", func(t *testing.T) {
		e := newEngine(t, t.TempDir(), &clock{now: t0}, map[string]workflow.Func{
			"wait": outputsValue,
		})
		start(t, e, "wait", "run-1", nil)
		start(t, e, "wait", "run-2", nil)
		tick(t, e)
		resume(t, e, "run-1", "approve", "ana")
		resume(t, e, "run-2", "approve", "bo")
		tick(t, e)
		wantOutput(t, e, "run-1", `"ana"`)
		wantOutput(t, e, "run-2", `"bo"`)
	})

	t.Run("an unknown run and a finished run are distinct errors", func(t *testing.T) {
		e := newEngine(t, t.TempDir(), &clock{now: t0}, map[string]workflow.Func{
			"noop": func(*workflow.Run) error { return nil },
		})
		start(t, e, "noop", "done", nil)
		advance(t, e, "done", workflow.StatusCompleted)
		missing, finished := e.Resume("nobody", "x", 1), e.Resume("done", "x", 1)
		if !errors.Is(missing, workflow.ErrNotFound) || errors.Is(missing, workflow.ErrFinished) {
			t.Errorf("Resume of an unknown run = %v, want ErrNotFound only", missing)
		}
		if !errors.Is(finished, workflow.ErrFinished) || errors.Is(finished, workflow.ErrNotFound) {
			t.Errorf("Resume of a finished run = %v, want ErrFinished only", finished)
		}
	})
}

// asker returns a workflow whose step "send" runs send, then waits on
// "reply" with no limit and records what it got.
func asker(send func() error, got *approval) workflow.Func {
	return func(r *workflow.Run) error {
		if err := r.Do("send", func(context.Context) error { return send() }); err != nil {
			return err
		}
		var ok bool
		return waiter("reply", 0, got, &ok)(r)
	}
}

func TestEarlyValueWaitsInTheRun(t *testing.T) {
	nothing := func() error { return nil }

	t.Run("a value sent between a step and its WaitFor is delivered", func(t *testing.T) {
		var e *workflow.Engine
		var got approval
		send := func() error { return e.Resume("run-1", "reply", approval{By: "fast"}) }
		e = newEngine(t, t.TempDir(), &clock{now: t0}, map[string]workflow.Func{
			"ask": asker(send, &got),
		})
		start(t, e, "ask", "run-1", nil)
		advance(t, e, "run-1", workflow.StatusCompleted)
		if got.By != "fast" {
			t.Errorf("WaitFor = %+v, want {By:fast}", got)
		}
	})

	t.Run("a value sent after WaitFor, before the run is saved waiting, is delivered",
		func(t *testing.T) {
			var e *workflow.Engine
			var got approval
			sent := false
			e = newEngine(t, t.TempDir(), &clock{now: t0}, map[string]workflow.Func{
				"ask": func(r *workflow.Run) error {
					v, _, err := workflow.WaitFor[approval](r, "reply", 0)
					if errors.Is(err, workflow.ErrSuspended) && !sent {
						sent = true
						if err := e.Resume("run-1", "reply", approval{By: "fast"}); err != nil {
							return err
						}
					}
					got = v
					return err
				},
			})
			start(t, e, "ask", "run-1", nil)
			tick(t, e)
			wantStatus(t, e, "run-1", workflow.StatusCompleted)
			if got.By != "fast" {
				t.Errorf("WaitFor = %+v, want {By:fast}", got)
			}
		})

	t.Run("a value sent before the run first advances is delivered", func(t *testing.T) {
		var got approval
		e := newEngine(t, t.TempDir(), &clock{now: t0}, map[string]workflow.Func{
			"ask": asker(nothing, &got),
		})
		start(t, e, "ask", "run-1", nil)
		resume(t, e, "run-1", "reply", approval{By: "early"})
		advance(t, e, "run-1", workflow.StatusCompleted)
		if got.By != "early" {
			t.Errorf("WaitFor = %+v, want {By:early}", got)
		}
	})

	t.Run("a value survives a new Engine and the last one wins", func(t *testing.T) {
		dir := t.TempDir()
		var got approval
		flows := map[string]workflow.Func{"ask": asker(nothing, &got)}
		first := newEngine(t, dir, &clock{now: t0}, flows)
		start(t, first, "ask", "run-1", nil)
		resume(t, first, "run-1", "reply", approval{By: "first"})
		resume(t, first, "run-1", "reply", approval{By: "second"})

		second := newEngine(t, dir, &clock{now: t0}, flows)
		tick(t, second)
		wantStatus(t, second, "run-1", workflow.StatusCompleted)
		if got.By != "second" {
			t.Errorf("WaitFor = %+v, want {By:second}", got)
		}
	})

	t.Run("a value sent while an advance runs survives that advance's saves",
		func(t *testing.T) {
			c := &clock{now: t0}
			inStep, release := make(chan struct{}), make(chan struct{})
			var got approval
			e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
				"ask": func(r *workflow.Run) error {
					err := r.Do("work", func(context.Context) error {
						close(inStep)
						<-release
						return nil
					})
					if err != nil {
						return err
					}
					if err := r.Sleep("nap", time.Hour); err != nil {
						return err
					}
					var ok bool
					return waiter("reply", 0, &got, &ok)(r)
				},
			})
			start(t, e, "ask", "run-1", nil)
			done := make(chan error)
			go func() {
				status, err := e.Advance(context.Background(), "run-1")
				if err == nil && status != workflow.StatusWaiting {
					err = errors.New("status " + string(status) + ", want waiting")
				}
				done <- err
			}()
			<-inStep
			resume(t, e, "run-1", "reply", approval{By: "mid-step"})
			close(release)
			if err := <-done; err != nil {
				t.Fatalf("first Advance: %v", err)
			}
			c.Add(time.Hour)
			advance(t, e, "run-1", workflow.StatusCompleted)
			if got.By != "mid-step" {
				t.Errorf("WaitFor = %+v, want {By:mid-step}", got)
			}
		})
}

func TestRetry(t *testing.T) {
	t.Run("tries again after the backoff, then fails naming the step", func(t *testing.T) {
		c := &clock{now: t0}
		tries := 0
		e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
			"flaky": func(r *workflow.Run) error {
				return r.Do("charge", func(context.Context) error {
					tries++
					return errors.New("card declined")
				})
			},
		})
		start(t, e, "flaky", "run-1", nil)
		advance(t, e, "run-1", workflow.StatusWaiting)
		if wake := info(t, e, "run-1").WakeAt; !wake.Equal(t0.Add(10 * time.Second)) {
			t.Fatalf("first retry at %v, want %v", wake, t0.Add(10*time.Second))
		}

		c.Add(9 * time.Second)
		tick(t, e)
		if tries != 1 {
			t.Fatalf("tries before the backoff = %d, want 1", tries)
		}
		c.Add(time.Second)
		if next := tick(t, e); tries != 2 || !next.Equal(c.Now().Add(time.Minute)) {
			t.Fatalf("after the first backoff: tries %d, next %v, want 2, %v",
				tries, next, c.Now().Add(time.Minute))
		}
		c.Add(time.Minute)
		tick(t, e)

		in := info(t, e, "run-1")
		if tries != 3 || in.Status != workflow.StatusFailed {
			t.Fatalf("tries, status = %d, %q, want 3, failed", tries, in.Status)
		}
		if !strings.Contains(in.Error, `"charge"`) || !strings.Contains(in.Error, "card declined") {
			t.Errorf("error = %q, want it to name the step and the cause", in.Error)
		}
	})

	t.Run("a later try succeeds", func(t *testing.T) {
		c := &clock{now: t0}
		tries := 0
		e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
			"flaky": func(r *workflow.Run) error {
				return r.Do("charge", func(context.Context) error {
					tries++
					if tries == 1 {
						return errors.New("timeout")
					}
					return nil
				}, workflow.Retry{Tries: 2, Backoff: []time.Duration{time.Second}})
			},
		})
		start(t, e, "flaky", "run-1", nil)
		advance(t, e, "run-1", workflow.StatusWaiting)
		c.Add(time.Second)
		tick(t, e)
		wantStatus(t, e, "run-1", workflow.StatusCompleted)
	})

	t.Run("Fatal fails at once", func(t *testing.T) {
		c := &clock{now: t0}
		tries := 0
		e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
			"bad": func(r *workflow.Run) error {
				return r.Do("parse", func(context.Context) error {
					tries++
					return workflow.Fatal(errors.New("bad input"))
				})
			},
		})
		start(t, e, "bad", "run-1", nil)
		advance(t, e, "run-1", workflow.StatusFailed)
		if tries != 1 {
			t.Errorf("tries = %d, want 1", tries)
		}
		if msg := info(t, e, "run-1").Error; !strings.Contains(msg, `"parse"`) {
			t.Errorf("error = %q, want it to name the step", msg)
		}
	})
}

func TestStartSameIDTwice(t *testing.T) {
	e := newEngine(t, t.TempDir(), &clock{now: t0}, map[string]workflow.Func{
		"noop": func(*workflow.Run) error { return nil },
	})
	start(t, e, "noop", "run-1", 1)
	started, err := e.Start("noop", "run-1", 2)
	if err != nil || started {
		t.Fatalf("second Start = %v, %v, want false, nil", started, err)
	}
	runs, err := e.List()
	if err != nil || len(runs) != 1 {
		t.Fatalf("List = %d runs, %v, want 1, nil", len(runs), err)
	}
}

func TestCancel(t *testing.T) {
	t.Run("stops the steps of a run under way", func(t *testing.T) {
		c := &clock{now: t0}
		started := make(chan struct{})
		second := 0
		e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
			"long": func(r *workflow.Run) error {
				err := r.Do("first", func(ctx context.Context) error {
					close(started)
					<-ctx.Done()
					return ctx.Err()
				})
				if err != nil {
					return err
				}
				return r.Do("second", func(context.Context) error { second++; return nil })
			},
		})
		start(t, e, "long", "run-1", nil)
		done := make(chan workflow.Status)
		go func() {
			status, _ := e.Advance(context.Background(), "run-1")
			done <- status
		}()
		<-started
		if err := e.Cancel("run-1", "not needed"); err != nil {
			t.Fatal(err)
		}
		if status := <-done; status != workflow.StatusCancelled {
			t.Fatalf("Advance = %q, want cancelled", status)
		}
		c.Add(time.Hour)
		tick(t, e)
		advance(t, e, "run-1", workflow.StatusCancelled)
		if in := info(t, e, "run-1"); in.Status != workflow.StatusCancelled ||
			in.Error != "not needed" {
			t.Errorf("run = %q, %q, want cancelled, %q", in.Status, in.Error, "not needed")
		}
		if second != 0 {
			t.Errorf("the step after Cancel ran %d times", second)
		}
	})

	t.Run("stops a waiting run", func(t *testing.T) {
		c := &clock{now: t0}
		after := 0
		e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
			"nap": func(r *workflow.Run) error {
				if err := r.Sleep("nap", time.Hour); err != nil {
					return err
				}
				return r.Do("after", func(context.Context) error { after++; return nil })
			},
		})
		start(t, e, "nap", "run-1", nil)
		advance(t, e, "run-1", workflow.StatusWaiting)
		if err := e.Cancel("run-1", "stop"); err != nil {
			t.Fatal(err)
		}
		c.Add(time.Hour)
		if next := tick(t, e); !next.IsZero() {
			t.Errorf("Tick = %v, want zero", next)
		}
		wantStatus(t, e, "run-1", workflow.StatusCancelled)
		if after != 0 {
			t.Errorf("the step after Cancel ran %d times", after)
		}
	})

	t.Run("a run left running is picked up by Tick", func(t *testing.T) {
		dir := t.TempDir()
		c := &clock{now: t0}
		ctx, stop := context.WithCancel(context.Background())
		var first, second int
		flows := map[string]workflow.Func{
			"crash": func(r *workflow.Run) error {
				if err := r.Do("first", func(context.Context) error { first++; return nil }); err != nil {
					return err
				}
				return r.Do("second", func(ctx context.Context) error {
					second++
					if second == 1 {
						stop() // the process goes away mid-step
						return ctx.Err()
					}
					return nil
				})
			},
		}
		dying := newEngine(t, dir, c, flows)
		start(t, dying, "crash", "run-1", nil)
		if status, err := dying.Advance(ctx, "run-1"); err == nil ||
			status != workflow.StatusRunning {
			t.Fatalf("interrupted Advance = %q, %v, want running and an error", status, err)
		}

		restarted := newEngine(t, dir, c, flows)
		tick(t, restarted)
		wantStatus(t, restarted, "run-1", workflow.StatusCompleted)
		if first != 1 || second != 2 {
			t.Errorf("first ran %d times, second %d, want 1 and 2", first, second)
		}
	})
}

func TestTickBeginsNoRunAfterItsContextEnds(t *testing.T) {
	inside, release := make(chan struct{}), make(chan struct{})
	secondRan := false
	cfg := workflow.Config{Now: (&clock{now: t0}).Now, Workers: 1}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{
		"first": func(r *workflow.Run) error {
			return r.Do("work", func(context.Context) error {
				close(inside)
				<-release
				return nil
			})
		},
		"second": func(r *workflow.Run) error {
			return r.Do("work", func(context.Context) error { secondRan = true; return nil })
		},
	})
	start(t, e, "first", "run-1", nil)
	start(t, e, "second", "run-2", nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error)
	go func() {
		_, err := e.Tick(ctx)
		done <- err
	}()
	<-inside // run-1 holds the one worker; Tick waits for it to take run-2
	cancel()
	close(release)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Tick = %v, want context.Canceled", err)
	}
	wantStatus(t, e, "run-2", workflow.StatusPending)
	if secondRan {
		t.Error("run-2's step ran after the context ended")
	}
}

func TestErrors(t *testing.T) {
	dir := t.TempDir()
	c := &clock{now: t0}
	noop := func(*workflow.Run) error { return nil }
	e := newEngine(t, dir, c, map[string]workflow.Func{"noop": noop})

	if _, err := e.Start("missing", "run-1", nil); err == nil {
		t.Error("Start of an unknown workflow: want an error")
	}
	if err := e.Register("noop", noop); err == nil {
		t.Error("Register of a name twice: want an error")
	}

	start(t, e, "noop", "run-1", nil)
	other := newEngine(t, dir, c, nil)
	if _, err := other.Advance(context.Background(), "run-1"); err == nil {
		t.Error("Advance of a run whose workflow is not registered: want an error")
	}
	if _, err := other.Tick(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "run-1") {
		t.Errorf(
			"Tick over a run whose workflow is not registered = %v, want an error naming run-1",
			err,
		)
	}
	if _, err := other.Advance(context.Background(), "nobody"); !errors.Is(
		err,
		workflow.ErrNotFound,
	) {
		t.Errorf("Advance of an unknown run = %v, want ErrNotFound", err)
	}
}

func TestInvalidIDs(t *testing.T) {
	e := newEngine(t, t.TempDir(), &clock{now: t0}, map[string]workflow.Func{
		"noop": func(*workflow.Run) error { return nil },
	})
	ids := []string{"", "Run-1", "../escape", "a/b", ".hidden", strings.Repeat("x", 129)}
	for _, id := range ids {
		_, startErr := e.Start("noop", id, nil)
		_, advanceErr := e.Advance(context.Background(), id)
		_, _, findErr := e.Find(id)
		calls := map[string]error{
			"Start":   startErr,
			"Advance": advanceErr,
			"Find":    findErr,
			"Resume":  e.Resume(id, "x", 1),
			"Cancel":  e.Cancel(id, "stop"),
		}
		for call, err := range calls {
			if err == nil || errors.Is(err, workflow.ErrNotFound) ||
				!strings.Contains(err.Error(), "not valid") {
				t.Errorf("%s(%q) = %v, want an error that the id is not valid", call, id, err)
			}
		}
	}
	if runs, err := e.List(); err != nil || len(runs) != 0 {
		t.Errorf("List = %d runs, %v, want 0, nil", len(runs), err)
	}
}
