package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/app/apptest"
	"github.com/mad01/thismoon/services/flows/internal/limit"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// fakeTicker returns what the test sets and counts its calls.
type fakeTicker struct {
	mu    sync.Mutex
	calls int
	next  time.Time
	err   error
}

func (f *fakeTicker) Tick(context.Context) (time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.next, f.err
}

func (f *fakeTicker) set(next time.Time, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next, f.err = next, err
}

func (f *fakeTicker) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// logLines collects what a loop logs.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logLines) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.lines)
}

// eventually fails the test unless cond holds within a few seconds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// runLoop runs a tick loop over tk on clock until the test ends, and
// returns its poke channel and its log.
func runLoop(t *testing.T, tk ticker, clock Clock) (chan<- struct{}, *logLines) {
	t.Helper()
	poke := make(chan struct{}, 1)
	logs := &logLines{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tickLoop{name: "demo", eng: tk, poke: poke, clock: clock, logf: logs.logf}.run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return poke, logs
}

// alarmsAre reports whether the clock's pending alarms are exactly want.
func alarmsAre(c *apptest.Clock, want ...time.Time) func() bool {
	return func() bool {
		return slices.EqualFunc(c.Alarms(), want, time.Time.Equal)
	}
}

func TestTickLoopWaitsForAPokeWhenNothingIsDue(t *testing.T) {
	tk := &fakeTicker{}
	clock := apptest.NewClock(t0)
	poke, _ := runLoop(t, tk, clock)
	eventually(t, "the first tick", func() bool { return tk.count() == 1 })
	if got := clock.Alarms(); len(got) != 0 {
		t.Errorf("alarms %v with nothing due, want none", got)
	}
	poke <- struct{}{}
	eventually(t, "a tick after the poke", func() bool { return tk.count() == 2 })
}

func TestTickLoopWakesAtTheNextWakeTime(t *testing.T) {
	tk := &fakeTicker{next: t0.Add(time.Minute)}
	clock := apptest.NewClock(t0)
	runLoop(t, tk, clock)
	eventually(t, "an alarm at the wake time", alarmsAre(clock, t0.Add(time.Minute)))
	if n := tk.count(); n != 1 {
		t.Fatalf("ticks before the wake time = %d, want 1", n)
	}
	tk.set(time.Time{}, nil)
	clock.Add(time.Minute)
	eventually(t, "a tick at the wake time", func() bool { return tk.count() == 2 })
}

func TestTickLoopErrorDoesNotSpin(t *testing.T) {
	boom := errors.New("workflow: run demo.k1: disk full")
	tk := &fakeTicker{err: boom}
	clock := apptest.NewClock(t0)
	_, logs := runLoop(t, tk, clock)

	eventually(t, "an alarm TickRetry after the error", alarmsAre(clock, t0.Add(TickRetry)))
	if n := tk.count(); n != 1 {
		t.Fatalf("ticks before TickRetry passed = %d, want 1", n)
	}
	clock.Add(TickRetry)
	eventually(t, "the tick after TickRetry", alarmsAre(clock, t0.Add(2*TickRetry)))
	if n, lines := tk.count(), logs.count(); n != 2 || lines != 1 {
		t.Fatalf("ticks, log lines = %d, %d after the same error twice, want 2, 1", n, lines)
	}

	tk.set(time.Time{}, errors.New("workflow: run demo.k2: disk full"))
	clock.Add(TickRetry)
	eventually(t, "a log line for a new error", func() bool { return logs.count() == 2 })
}

func TestTickLoopErrorWaitsForAnEarlierWake(t *testing.T) {
	tk := &fakeTicker{next: t0.Add(time.Second), err: errors.New("boom")}
	clock := apptest.NewClock(t0)
	runLoop(t, tk, clock)
	eventually(
		t,
		"an alarm at the wake time, before TickRetry",
		alarmsAre(clock, t0.Add(time.Second)),
	)
}

func TestTickLoopEndsWithItsContext(t *testing.T) {
	tk := &fakeTicker{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		loop := tickLoop{
			name:  "demo",
			eng:   tk,
			poke:  make(chan struct{}),
			clock: apptest.NewClock(t0),
		}
		loop.run(ctx)
	}()
	eventually(t, "the first tick", func() bool { return tk.count() == 1 })
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop did not end with its context")
	}
}

// TestGateCountsDeclaredStepsOnly: a step flows adds, named with a leading
// "_", runs without taking a try from the limit.
func TestGateCountsDeclaredStepsOnly(t *testing.T) {
	lim, err := limit.New(limit.Config{
		Path:      filepath.Join(t.TempDir(), "limits.json"),
		Workflows: map[string]limit.Limit{"demo": {Tries: 1, Per: time.Hour}},
		Now:       func() time.Time { return t0 },
	})
	if err != nil {
		t.Fatal(err)
	}
	gate := gateOn(lim)
	try := func(step string) time.Time {
		until, _ := gate(workflow.Try{Run: "demo.k1", Workflow: "demo", Step: step, Attempt: 1})
		return until
	}
	if !try("_emit").IsZero() || !try("work").IsZero() {
		t.Fatal("the first declared try was held")
	}
	if until := try("work"); !until.Equal(t0.Add(time.Hour)) {
		t.Errorf("the second declared try is held until %v, want %v", until, t0.Add(time.Hour))
	}
	if !try("_emit").IsZero() {
		t.Error("a _ step was held by a full window")
	}
}

func TestSelectionReason(t *testing.T) {
	waitingAck := workflow.Info{ID: "demo.a", Status: workflow.StatusWaiting, Wait: "ack"}
	held := workflow.Info{
		ID:     "demo.h",
		Status: workflow.StatusWaiting,
		Held:   "limit demo: 1 try per 1h",
	}
	done := workflow.Info{ID: "demo.d", Status: workflow.StatusCompleted}
	running := workflow.Info{ID: "demo.r", Status: workflow.StatusRunning}
	tests := []struct {
		name string
		sel  Selection
		in   workflow.Info
		want string
	}{
		{
			"by id, waiting on for",
			Selection{IDs: []string{"demo.a"}, For: "ack"},
			waitingAck,
			ReasonWaiting,
		},
		{"by id, any wait", Selection{IDs: []string{"demo.a"}}, waitingAck, ReasonWaiting},
		{"by id, other wait", Selection{IDs: []string{"demo.a"}, For: "nack"}, waitingAck, ""},
		{
			"by prefix, waiting",
			Selection{Prefixes: []string{"demo."}, For: "ack"},
			waitingAck,
			ReasonWaiting,
		},
		{"by prefix, other prefix", Selection{Prefixes: []string{"other."}}, waitingAck, ""},
		{"held by a limit", Selection{IDs: []string{"demo.h"}}, held, ""},
		{"by id, finished", Selection{IDs: []string{"demo.d"}}, done, ReasonFinished},
		{"by prefix, finished", Selection{Prefixes: []string{"demo."}}, done, ""},
		{"by id, running", Selection{IDs: []string{"demo.r"}}, running, ""},
	}
	for _, tc := range tests {
		if got := tc.sel.reason(tc.in); got != tc.want {
			t.Errorf("%s: reason = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestMayOwn(t *testing.T) {
	tests := []struct {
		name, prefix string
		want         bool
	}{
		{"demo", "", true},
		{"demo", "d", true},
		{"demo", "demo", true},
		{"demo", "demo.", true},
		{"demo", "demo.k", true},
		{"demo", "demox", false},
		{"demo", "demo-two.", false},
		{"demo-two", "demo", true},
	}
	for _, tc := range tests {
		if got := mayOwn(tc.name, tc.prefix); got != tc.want {
			t.Errorf("mayOwn(%q, %q) = %v, want %v", tc.name, tc.prefix, got, tc.want)
		}
	}
}
