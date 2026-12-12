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

// alarmsAt reports whether the clock's pending alarms are at exactly want.
func alarmsAt(c *clock, want ...time.Time) func() bool {
	return func() bool { return slices.EqualFunc(c.pending(), want, time.Time.Equal) }
}

// A run that suspends in the call, with a wake time a scan never saw,
// starts once that time has come and a worker frees, while another step
// still blocks. No alarm is set, so the freed worker is what starts it.
func TestTickStartsARunThatSleptInTheCallWhenAWorkerFrees(t *testing.T) {
	c := &clock{now: t0}
	b := newBlocker()
	cfg := workflow.Config{Now: c.Now, Workers: 3}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{
		"block": b.flow, "sleep": sleeper,
	})
	start(t, e, "block", "slow-a", nil)
	start(t, e, "block", "slow-b", nil)
	start(t, e, "sleep", "nap", nil)
	bg := tickInBackground(context.Background(), t, e, b.letGo)
	b.next(t)
	b.next(t)
	eventually(t, "nap sleeps", statusIs(e, "nap", workflow.StatusWaiting))
	time.Sleep(5 * time.Millisecond) // room for the call to take nap's report

	c.Add(2 * time.Minute)
	b.letGoOf("slow-a")
	eventually(t, "nap completes while slow-b blocks", statusIs(e, "nap", workflow.StatusCompleted))
	wantStatus(t, e, "slow-b", workflow.StatusRunning)

	b.letGo()
	if _, err := bg.result(t); err != nil {
		t.Fatalf("Tick: %v", err)
	}
}

// A run whose sleep, retry backoff or gate hold ends while the only step
// under way blocks starts when the clock gets there, by Config.Alarm, with
// no report and no wake. The alarm is dropped when Tick returns.
func TestTickAlarmStartsARunWhoseTimeComesWhileAnotherBlocks(t *testing.T) {
	cases := []struct {
		name string
		make func() (workflow.Func, func(workflow.Try) (time.Time, string))
	}{
		{"a sleep", func() (workflow.Func, func(workflow.Try) (time.Time, string)) {
			return sleeper, nil
		}},
		{"a retry backoff", func() (workflow.Func, func(workflow.Try) (time.Time, string)) {
			var calls atomic.Int32
			return func(r *workflow.Run) error {
				return r.Do("work", func(context.Context) error {
					if calls.Add(1) == 1 {
						return errors.New("flaky")
					}
					return nil
				}, workflow.Retry{Tries: 2, Backoff: []time.Duration{time.Minute}})
			}, nil
		}},
		{"a gate hold", func() (workflow.Func, func(workflow.Try) (time.Time, string)) {
			var asked atomic.Int32
			return oneStep, func(try workflow.Try) (time.Time, string) {
				if try.Workflow == "late" && asked.Add(1) == 1 {
					return t0.Add(time.Minute), "limit late"
				}
				return time.Time{}, ""
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &clock{now: t0}
			b := newBlocker()
			flow, gate := tc.make()
			cfg := workflow.Config{Now: c.Now, Alarm: c.Alarm, Workers: 2, Gate: gate}
			e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{
				"block": b.flow, "late": flow,
			})
			start(t, e, "late", "late", nil)
			advance(t, e, "late", workflow.StatusWaiting)
			if at := info(t, e, "late").WakeAt; !at.Equal(t0.Add(time.Minute)) {
				t.Fatalf("late wakes at %v, want %v", at, t0.Add(time.Minute))
			}
			start(t, e, "block", "slow", nil)
			bg := tickInBackground(context.Background(), t, e, b.letGo)
			b.next(t)
			eventually(t, "an alarm at late's wake time", alarmsAt(c, t0.Add(time.Minute)))

			c.Add(time.Minute)
			eventually(t, "late completes while slow blocks",
				statusIs(e, "late", workflow.StatusCompleted))
			wantStatus(t, e, "slow", workflow.StatusRunning)

			b.letGo()
			if _, err := bg.result(t); err != nil {
				t.Fatalf("Tick: %v", err)
			}
			if at := c.pending(); len(at) != 0 {
				t.Errorf("alarms at %v left after Tick returned, want none", at)
			}
		})
	}
}

// A run the gate holds again each time its hold ends, each time until a
// later time, as a limit window that others filled again does, is never
// stuck: the alarm starts it at each time while another step blocks, all
// in one Tick call, until the gate lets the try run.
func TestTickAlarmStartsARunHeldAgainUntilLaterTimes(t *testing.T) {
	c := &clock{now: t0}
	holds := []time.Time{t0.Add(time.Minute), t0.Add(2 * time.Minute), t0.Add(3 * time.Minute)}
	var asked, calls atomic.Int32
	ask := func(try workflow.Try) (time.Time, string) {
		if try.Workflow != "held" {
			return time.Time{}, ""
		}
		if n := int(asked.Add(1)); n <= len(holds) {
			return holds[n-1], "window full"
		}
		return time.Time{}, ""
	}
	b := newBlocker()
	cfg := workflow.Config{Now: c.Now, Alarm: c.Alarm, Workers: 2, Gate: ask}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{
		"block": b.flow,
		"held":  counted(&calls, nil, workflow.Retry{}),
	})
	start(t, e, "block", "slow", nil)
	start(t, e, "held", "held", nil)
	bg := tickInBackground(context.Background(), t, e, b.letGo)
	b.next(t)
	for _, at := range holds {
		eventually(t, fmt.Sprintf("an alarm at %v", at), alarmsAt(c, at))
		c.Add(time.Minute)
	}
	eventually(t, "held completes while slow blocks", statusIs(e, "held", workflow.StatusCompleted))
	wantStatus(t, e, "slow", workflow.StatusRunning)
	if asked.Load() != 4 || calls.Load() != 1 {
		t.Errorf("the gate was asked %d times and the step ran %d times, want 4 and 1",
			asked.Load(), calls.Load())
	}

	b.letGo()
	if next, err := bg.result(t); err != nil || !next.IsZero() {
		t.Errorf("Tick = %v, %v, want zero, nil", next, err)
	}
}

// A gate that holds a run until now, with an alarm set, is asked twice in
// the call and no more, while another step keeps the call busy, and Tick
// asks its caller back a second later.
func TestTickAlarmDoesNotSpinOnARunHeldUntilNow(t *testing.T) {
	c := &clock{now: t0}
	var asked, calls atomic.Int32
	ask := func(try workflow.Try) (time.Time, string) {
		if try.Workflow != "held" {
			return time.Time{}, ""
		}
		asked.Add(1)
		return c.Now(), "now"
	}
	b := newBlocker()
	cfg := workflow.Config{Now: c.Now, Alarm: c.Alarm, Workers: 2, Gate: ask}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{
		"block": b.flow,
		"held":  counted(&calls, nil, workflow.Retry{}),
	})
	start(t, e, "block", "slow", nil)
	start(t, e, "held", "held", nil)
	bg := tickInBackground(context.Background(), t, e, b.letGo)
	b.next(t)
	eventually(t, "the gate is asked twice", func() bool { return asked.Load() >= 2 })
	time.Sleep(5 * time.Millisecond) // room for a spin to show

	b.letGo()
	next, err := bg.result(t)
	if err != nil || !next.Equal(t0.Add(time.Second)) {
		t.Errorf("Tick = %v, %v, want %v, nil", next, err, t0.Add(time.Second))
	}
	if asked.Load() != 2 || calls.Load() != 0 {
		t.Errorf("the gate was asked %d times and the step ran %d times, want 2 and 0",
			asked.Load(), calls.Load())
	}
}

// napFor is a workflow that sleeps for d.
func napFor(d time.Duration) workflow.Func {
	return func(r *workflow.Run) error { return r.Sleep("nap", d) }
}

// With neither Now nor Alarm set, Tick sets a real timer: a short sleep
// ends while the only step under way blocks.
func TestTickWithNoClockSetsARealTimer(t *testing.T) {
	b := newBlocker()
	e := newEngineConfig(t, t.TempDir(), workflow.Config{Workers: 2}, map[string]workflow.Func{
		"block": b.flow, "sleep": napFor(20 * time.Millisecond),
	})
	start(t, e, "sleep", "nap", nil)
	advance(t, e, "nap", workflow.StatusWaiting)
	start(t, e, "block", "slow", nil)
	bg := tickInBackground(context.Background(), t, e, b.letGo)
	b.next(t)
	eventually(t, "nap completes while slow blocks", statusIs(e, "nap", workflow.StatusCompleted))
	wantStatus(t, e, "slow", workflow.StatusRunning)

	b.letGo()
	if _, err := bg.result(t); err != nil {
		t.Fatalf("Tick: %v", err)
	}
}

// With Now set and no Alarm, Tick sets no timer: a run whose time comes
// while the only step under way blocks starts when that step ends, in the
// same call. The clock reads the wall clock's time when nap goes to sleep,
// so a real timer would ring after the test has moved the clock on.
func TestTickWithNowAndNoAlarmSetsNoTimer(t *testing.T) {
	c := &clock{now: t0}
	b := newBlocker()
	cfg := workflow.Config{Now: c.Now, Workers: 2}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{
		"block": b.flow, "sleep": napFor(30 * time.Millisecond),
	})
	start(t, e, "sleep", "nap", nil)
	start(t, e, "block", "slow", nil)
	c.Add(time.Since(c.Now()))
	advance(t, e, "nap", workflow.StatusWaiting)
	bg := tickInBackground(context.Background(), t, e, b.letGo)
	b.next(t)

	c.Add(time.Minute)
	time.Sleep(50 * time.Millisecond) // room for a timer to ring
	wantStatus(t, e, "nap", workflow.StatusWaiting)

	b.letGo()
	if _, err := bg.result(t); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	wantStatus(t, e, "nap", workflow.StatusCompleted)
}

// An alarm Tick set and that never rang is dropped when Tick returns.
func TestTickDropsItsAlarmWhenItReturns(t *testing.T) {
	c := &clock{now: t0}
	b := newBlocker()
	cfg := workflow.Config{Now: c.Now, Alarm: c.Alarm, Workers: 2}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{
		"block": b.flow, "sleep": sleeper,
	})
	start(t, e, "sleep", "nap", nil)
	advance(t, e, "nap", workflow.StatusWaiting)
	start(t, e, "block", "slow", nil)
	bg := tickInBackground(context.Background(), t, e, b.letGo)
	b.next(t)
	eventually(t, "an alarm at nap's wake time", alarmsAt(c, t0.Add(time.Minute)))

	b.letGo()
	next, err := bg.result(t)
	if err != nil || !next.Equal(t0.Add(time.Minute)) {
		t.Errorf("Tick = %v, %v, want %v, nil", next, err, t0.Add(time.Minute))
	}
	if at := c.pending(); len(at) != 0 {
		t.Errorf("alarms at %v left after Tick returned, want none", at)
	}
}

// Each alarm that rings costs one scan: a Tick call over two sleeps that
// end a minute apart while a step blocks lists the store four times, once
// at the start, once per alarm and once at the end.
func TestTickAlarmCostsOneScanPerRing(t *testing.T) {
	c := &clock{now: t0}
	store := newHookStore(t, t.TempDir())
	b := newBlocker()
	cfg := workflow.Config{Now: c.Now, Alarm: c.Alarm, Workers: 2}
	e := newPoolEngine(t, store, cfg, map[string]workflow.Func{
		"block":  b.flow,
		"sleep":  sleeper,
		"sleep2": func(r *workflow.Run) error { return r.Sleep("nap", 2*time.Minute) },
	})
	start(t, e, "sleep", "nap-1", nil)
	advance(t, e, "nap-1", workflow.StatusWaiting)
	start(t, e, "sleep2", "nap-2", nil)
	advance(t, e, "nap-2", workflow.StatusWaiting)
	start(t, e, "block", "slow", nil)
	store.listed()

	bg := tickInBackground(context.Background(), t, e, b.letGo)
	b.next(t)
	for i, id := range []string{"nap-1", "nap-2"} {
		at := t0.Add(time.Duration(i+1) * time.Minute)
		eventually(t, "an alarm at "+id+"'s wake time", alarmsAt(c, at))
		c.Add(time.Minute)
		eventually(t, id+" completes while slow blocks", statusIs(e, id, workflow.StatusCompleted))
	}
	time.Sleep(5 * time.Millisecond) // room for extra scans to show

	b.letGo()
	if _, err := bg.result(t); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if lists := store.listed(); lists != 4 {
		t.Errorf("Tick listed the store %d times, want 4", lists)
	}
}

// An Alarm that rings before Now gets to its time is not set again for
// that time, so it cannot make Tick spin; the run waits for the next scan.
func TestTickDoesNotSpinOnAnAlarmThatRingsEarly(t *testing.T) {
	c, ahead := &clock{now: t0}, &clock{now: t0.Add(time.Hour)}
	b := newBlocker()
	cfg := workflow.Config{Now: c.Now, Alarm: ahead.Alarm, Workers: 2}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{
		"block": b.flow, "sleep": sleeper,
	})
	start(t, e, "sleep", "nap", nil)
	advance(t, e, "nap", workflow.StatusWaiting)
	start(t, e, "block", "slow", nil)
	bg := tickInBackground(context.Background(), t, e, b.letGo)
	b.next(t)
	eventually(t, "an alarm", func() bool { return ahead.alarmsSet() > 0 })
	time.Sleep(5 * time.Millisecond) // room for a spin to show
	if n := ahead.alarmsSet(); n != 1 {
		t.Errorf("%d alarms set for one wake time, want 1", n)
	}

	b.letGo()
	next, err := bg.result(t)
	if err != nil || !next.Equal(t0.Add(time.Minute)) {
		t.Errorf("Tick = %v, %v, want %v, nil", next, err, t0.Add(time.Minute))
	}
	wantStatus(t, e, "nap", workflow.StatusWaiting)
}

// A run a Tick call found due, which an Advance from outside then left
// sleeping before the call started it, starts at its wake time while
// another step blocks: the call learns that time when it tries the run.
func TestTickLearnsAWakeTimeAnAdvanceFromOutsideSet(t *testing.T) {
	c := &clock{now: t0}
	b := newBlocker()
	cfg := workflow.Config{Now: c.Now, Alarm: c.Alarm, Workers: 2}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{
		"block": b.flow, "sleep": sleeper,
	})
	start(t, e, "block", "a-slow", nil)
	start(t, e, "block", "b-slow", nil)
	start(t, e, "sleep", "c-nap", nil)
	bg := tickInBackground(context.Background(), t, e, b.letGo)
	b.next(t)
	b.next(t)
	advance(t, e, "c-nap", workflow.StatusWaiting)

	b.letGoOf("a-slow")
	eventually(t, "an alarm at c-nap's wake time", alarmsAt(c, t0.Add(time.Minute)))
	c.Add(time.Minute)
	eventually(t, "c-nap completes while b-slow blocks",
		statusIs(e, "c-nap", workflow.StatusCompleted))
	wantStatus(t, e, "b-slow", workflow.StatusRunning)

	b.letGo()
	if _, err := bg.result(t); err != nil {
		t.Fatalf("Tick: %v", err)
	}
}

// An Advance from outside that ends a child wakes a running Tick call, so
// the parent awaiting the child starts on a free worker while another step
// blocks.
func TestTickStartsAParentWhoseChildAnAdvanceFromOutsideEnds(t *testing.T) {
	b := newBlocker()
	cfg := workflow.Config{Now: (&clock{now: t0}).Now, Workers: 2}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{
		"block": b.flow, "kid": b.flow, "parent": parentOfKid,
	})
	start(t, e, "parent", "parent", nil)
	advance(t, e, "parent", workflow.StatusWaiting)
	start(t, e, "block", "slow", nil)
	kidDone := make(chan error, 1)
	go func() {
		_, err := e.Advance(context.Background(), "kid")
		kidDone <- err
	}()
	if id := b.next(t); id != "kid" {
		t.Fatalf("step of %s started, want kid", id)
	}
	bg := tickInBackground(context.Background(), t, e, b.letGo)
	if id := b.next(t); id != "slow" {
		t.Fatalf("step of %s started, want slow", id)
	}

	b.letGoOf("kid")
	if err := <-kidDone; err != nil {
		t.Fatalf("Advance(kid): %v", err)
	}
	eventually(t, "parent completes while slow blocks",
		statusIs(e, "parent", workflow.StatusCompleted))
	wantStatus(t, e, "slow", workflow.StatusRunning)

	b.letGo()
	if _, err := bg.result(t); err != nil {
		t.Fatalf("Tick: %v", err)
	}
}

// startsAndWaits returns a workflow that starts a child of kid, when kid
// is not empty, waits for a value named go, and then fails.
func startsAndWaits(kid string) workflow.Func {
	return func(r *workflow.Run) error {
		if kid != "" {
			if err := r.Start(kid, kid, nil); err != nil {
				return err
			}
		}
		if err := waitsForGo(r); err != nil {
			return err
		}
		return errors.New("boom")
	}
}

// A root that fails while its cascade can cancel neither its child nor
// its grandchild leaves the child due. The same Tick call cancels it while
// another step blocks, and then the grandchild, which that makes due.
func TestTickCancelsTheRunsTheCascadeMissedWhileAnotherBlocks(t *testing.T) {
	store := newHookStore(t, t.TempDir())
	b := newBlocker()
	cfg := workflow.Config{Now: (&clock{now: t0}).Now, Workers: 2}
	e := newPoolEngine(t, store, cfg, map[string]workflow.Func{
		"block":    b.flow,
		"root":     startsAndWaits("kid"),
		"kid":      startsAndWaits("grandkid"),
		"grandkid": startsAndWaits(""),
	})
	start(t, e, "root", "root", nil)
	for _, id := range []string{"root", "kid", "grandkid"} {
		advance(t, e, id, workflow.StatusWaiting)
	}
	start(t, e, "block", "slow", nil)
	bg := tickInBackground(context.Background(), t, e, b.letGo)
	b.next(t)

	store.failNextSave("kid")
	store.failNextSave("grandkid")
	resume(t, e, "root", "go", "now")
	for _, id := range []string{"kid", "grandkid"} {
		eventually(
			t,
			id+" is cancelled while slow blocks",
			statusIs(e, id, workflow.StatusCancelled),
		)
	}
	wantStatus(t, e, "root", workflow.StatusFailed)
	wantStatus(t, e, "slow", workflow.StatusRunning)

	b.letGo()
	if _, err := bg.result(t); err == nil || !strings.Contains(err.Error(), "run root") {
		t.Errorf("Tick = %v, want an error naming run root", err)
	}
}

// listHookStore runs after once, when the store is first listed.
type listHookStore struct {
	workflow.Store
	once  sync.Once
	after func()
}

func (s *listHookStore) List() ([]string, error) {
	ids, err := s.Store.List()
	s.once.Do(s.after)
	return ids, err
}

// A Start whose save lands after the last scan listed the store, with no
// advance under way, is advanced by the same Tick call.
func TestTickAdvancesAStartThatLandsDuringItsLastScan(t *testing.T) {
	files, err := workflow.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store := &listHookStore{Store: files}
	cfg := workflow.Config{Now: (&clock{now: t0}).Now}
	e := newPoolEngine(t, store, cfg, map[string]workflow.Func{"step": oneStep})
	store.after = func() { start(t, e, "step", "late", nil) }

	tick(t, e)
	wantStatus(t, e, "late", workflow.StatusCompleted)
}

// A Resume that lands while its run's advance is under way, after WaitFor
// looked, is acted on once that advance reports, in the same call, while
// another step blocks.
func TestTickActsOnAResumeThatLandsDuringTheRunsAdvance(t *testing.T) {
	suspended, proceed := make(chan struct{}, 1), make(chan struct{})
	late := func(r *workflow.Run) error {
		_, _, err := workflow.WaitFor[string](r, "go", 0)
		if errors.Is(err, workflow.ErrSuspended) {
			suspended <- struct{}{}
			<-proceed
		}
		return err
	}
	b := newBlocker()
	cfg := workflow.Config{Now: (&clock{now: t0}).Now, Workers: 2}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{
		"block": b.flow, "late": late,
	})
	start(t, e, "late", "late", nil)
	start(t, e, "block", "slow", nil)
	bg := tickInBackground(context.Background(), t, e, func() {
		b.letGo()
		closeOnce(proceed)
	})
	b.next(t)
	select {
	case <-suspended:
	case <-time.After(5 * time.Second):
		t.Fatal("late did not suspend within 5s")
	}

	resume(t, e, "late", "go", "now")
	closeOnce(proceed)
	eventually(t, "late completes while slow blocks", statusIs(e, "late", workflow.StatusCompleted))
	wantStatus(t, e, "slow", workflow.StatusRunning)

	b.letGo()
	if _, err := bg.result(t); err != nil {
		t.Fatalf("Tick: %v", err)
	}
}
