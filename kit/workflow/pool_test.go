package workflow_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
)

// blocker is a workflow of one step that sends the run's id on entered
// when the step starts, and holds the step until the test lets that run
// go. It counts the steps under way, and the most there were at once.
type blocker struct {
	entered      chan string
	inside, most atomic.Int32

	mu    sync.Mutex
	gates map[string]chan struct{} // by run id; closed lets the step end
	open  bool                     // every gate is open, also those to come
}

func newBlocker() *blocker {
	return &blocker{entered: make(chan string, 256), gates: map[string]chan struct{}{}}
}

func (b *blocker) flow(r *workflow.Run) error {
	return r.Do("work", func(context.Context) error {
		n := b.inside.Add(1)
		for m := b.most.Load(); n > m && !b.most.CompareAndSwap(m, n); m = b.most.Load() {
		}
		b.entered <- r.ID()
		<-b.gate(r.ID())
		b.inside.Add(-1)
		return nil
	})
}

// gate returns the gate of the run id. The caller holds no lock.
func (b *blocker) gate(id string) chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.gateLocked(id)
}

func (b *blocker) gateLocked(id string) chan struct{} {
	g, ok := b.gates[id]
	if !ok {
		g = make(chan struct{})
		if b.open {
			close(g)
		}
		b.gates[id] = g
	}
	return g
}

// letGoOf ends the step of the run id.
func (b *blocker) letGoOf(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	closeOnce(b.gateLocked(id))
}

// letGo ends every step the blocker holds, and lets every later one run.
func (b *blocker) letGo() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.open = true
	for _, g := range b.gates {
		closeOnce(g)
	}
}

func closeOnce(g chan struct{}) {
	select {
	case <-g:
	default:
		close(g)
	}
}

// next returns the id of the next run whose step starts.
func (b *blocker) next(t *testing.T) string {
	t.Helper()
	select {
	case id := <-b.entered:
		return id
	case <-time.After(5 * time.Second):
		t.Fatal("no step started within 5s")
		return ""
	}
}

// ticking is a Tick call under way in another goroutine.
type ticking struct {
	done chan struct{}
	next time.Time
	err  error
}

// tickInBackground runs Tick in a goroutine. Its cleanup lets the steps go
// and waits for Tick, so no advance writes to the store after the test.
func tickInBackground(
	ctx context.Context, t *testing.T, e *workflow.Engine, letGo func(),
) *ticking {
	t.Helper()
	bg := &ticking{done: make(chan struct{})}
	go func() {
		defer close(bg.done)
		bg.next, bg.err = e.Tick(ctx)
	}()
	t.Cleanup(func() {
		letGo()
		<-bg.done
	})
	return bg
}

// result waits for the Tick call to return.
func (bg *ticking) result(t *testing.T) (time.Time, error) {
	t.Helper()
	select {
	case <-bg.done:
		return bg.next, bg.err
	case <-time.After(10 * time.Second):
		t.Fatal("Tick did not return within 10s")
		return time.Time{}, nil
	}
}

// eventually polls cond every millisecond, and fails the test when it does
// not hold within 5s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within 5s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// statusIs reports whether the run id is in the store with status want.
func statusIs(e *workflow.Engine, id string, want workflow.Status) func() bool {
	return func() bool {
		in, ok, err := e.Find(id)
		return err == nil && ok && in.Status == want
	}
}

func newPoolEngine(
	t *testing.T, store workflow.Store, cfg workflow.Config, flows map[string]workflow.Func,
) *workflow.Engine {
	t.Helper()
	e := workflow.New(store, cfg)
	for name, fn := range flows {
		if err := e.Register(name, fn); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func oneStep(r *workflow.Run) error {
	return r.Do("work", func(context.Context) error { return nil })
}

// A run that becomes due while another run's step is under way starts on
// a free worker at once, in the same Tick call, whether a Start or a
// Resume makes it due.
func TestTickStartsADueRunWhileAnotherBlocks(t *testing.T) {
	for _, how := range []string{"started", "resumed"} {
		t.Run(how, func(t *testing.T) {
			b := newBlocker()
			cfg := workflow.Config{Now: (&clock{now: t0}).Now, Workers: 4}
			e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{
				"block": b.flow, "step": oneStep, "wait": waitsForGo,
			})
			start(t, e, "block", "slow", nil)
			if how == "resumed" {
				start(t, e, "wait", "late", nil)
				advance(t, e, "late", workflow.StatusWaiting)
			}
			bg := tickInBackground(context.Background(), t, e, b.letGo)
			b.next(t)
			if how == "started" {
				start(t, e, "step", "late", nil)
			} else {
				resume(t, e, "late", "go", "now")
			}
			eventually(t, "late completes while slow blocks",
				statusIs(e, "late", workflow.StatusCompleted))
			wantStatus(t, e, "slow", workflow.StatusRunning)

			b.letGo()
			if _, err := bg.result(t); err != nil {
				t.Fatalf("Tick: %v", err)
			}
			wantStatus(t, e, "slow", workflow.StatusCompleted)
		})
	}
}

// With W workers and more due runs than that, W steps run at once, and
// each step that ends starts the next due run while the others block.
func TestTickKeepsItsWorkersBusy(t *testing.T) {
	const workers, runs = 3, 7
	b := newBlocker()
	cfg := workflow.Config{Now: (&clock{now: t0}).Now, Workers: workers}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{"block": b.flow})
	for i := range runs {
		start(t, e, "block", fmt.Sprintf("run-%d", i), nil)
	}
	bg := tickInBackground(context.Background(), t, e, b.letGo)

	var under []string
	for range workers {
		under = append(under, b.next(t))
	}
	if n := b.inside.Load(); n != workers {
		t.Fatalf("%d steps under way, want %d", n, workers)
	}
	for range runs - workers {
		b.letGoOf(under[0])
		under = append(under[1:], b.next(t))
	}
	b.letGo()
	if _, err := bg.result(t); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if m := b.most.Load(); m != workers {
		t.Errorf("at most %d steps ran at once, want %d", m, workers)
	}
	for i := range runs {
		wantStatus(t, e, fmt.Sprintf("run-%d", i), workflow.StatusCompleted)
	}
}

// With one worker, Tick advances one run at a time, oldest first.
func TestTickWithOneWorkerRunsInOrder(t *testing.T) {
	c := &clock{now: t0}
	b := newBlocker()
	b.letGo()
	cfg := workflow.Config{Now: c.Now, Workers: 1}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{"block": b.flow})
	ids := []string{"run-e", "run-d", "run-c", "run-b", "run-a"}
	for _, id := range ids {
		start(t, e, "block", id, nil)
		c.Add(time.Second)
	}
	tick(t, e)
	var got []string
	for range ids {
		got = append(got, b.next(t))
	}
	if !slices.Equal(got, ids) || b.most.Load() != 1 {
		t.Errorf("steps ran in the order %v, at most %d at once, want %v one at a time",
			got, b.most.Load(), ids)
	}
}

// A chain of parents and children ends in the same Tick call while
// another run's step blocks: each child that ends makes its parent due,
// and a free worker takes it.
func TestTickEndsAChainWhileAnotherRunBlocks(t *testing.T) {
	b := newBlocker()
	cfg := workflow.Config{Now: (&clock{now: t0}).Now, Workers: 2}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{
		"block": b.flow,
		"a":     chain("a", "b"),
		"b":     chain("b", "c"),
		"c":     chain("c", ""),
	})
	start(t, e, "block", "slow", nil)
	start(t, e, "a", "a", nil)
	bg := tickInBackground(context.Background(), t, e, b.letGo)
	b.next(t)
	eventually(t, "a completes while slow blocks", statusIs(e, "a", workflow.StatusCompleted))
	wantOutput(t, e, "a", `"cba"`)
	wantStatus(t, e, "slow", workflow.StatusRunning)

	b.letGo()
	if next, err := bg.result(t); err != nil || !next.IsZero() {
		t.Fatalf("Tick = %v, %v, want zero, nil", next, err)
	}
}

// A run the gate holds until a time that has passed is advanced twice in
// a Tick call and no more, while another run's step keeps the call busy.
func TestTickDoesNotSpinOnAHeldRunWhileAnotherBlocks(t *testing.T) {
	c := &clock{now: t0}
	var asked, calls atomic.Int32
	ask := func(try workflow.Try) (time.Time, string) {
		if try.Workflow != "held" {
			return time.Time{}, ""
		}
		asked.Add(1)
		return c.Now().Add(-time.Second), "behind"
	}
	b := newBlocker()
	cfg := workflow.Config{Now: c.Now, Workers: 2, Gate: ask}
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

// A run whose advance fails is not advanced again in the call, however
// often other runs make the call scan again while a step blocks.
func TestTickTriesAFailedAdvanceOnceWhileOthersRun(t *testing.T) {
	store := newHookStore(t, t.TempDir())
	b := newBlocker()
	cfg := workflow.Config{Now: (&clock{now: t0}).Now, Workers: 2}
	e := newPoolEngine(t, store, cfg, map[string]workflow.Func{"block": b.flow, "step": oneStep})
	start(t, e, "step", "broken", nil)
	start(t, e, "block", "slow", nil)
	var failAgain func() error
	failAgain = func() error {
		store.onNextSave("broken", failAgain)
		return errors.New("disk full")
	}
	store.onNextSave("broken", failAgain)
	store.counts()

	bg := tickInBackground(context.Background(), t, e, b.letGo)
	b.next(t)
	for i := range 5 {
		id := fmt.Sprintf("late-%d", i)
		start(t, e, "step", id, nil)
		eventually(t, id+" completes while slow blocks", statusIs(e, id, workflow.StatusCompleted))
	}
	b.letGo()
	if _, err := bg.result(t); err == nil || !strings.Contains(err.Error(), "run broken") {
		t.Errorf("Tick = %v, want an error naming run broken", err)
	}
	if _, saves := store.counts(); saves["broken"] != 1 {
		t.Errorf("Tick tried to save broken %d times, want 1", saves["broken"])
	}
}

// When its context ends, Tick starts no more runs, returns once the steps
// under way have ended, and leaves the due runs it did not start pending.
func TestTickStopsStartingRunsWhenItsContextEnds(t *testing.T) {
	b := newBlocker()
	var quick atomic.Int32
	cfg := workflow.Config{Now: (&clock{now: t0}).Now, Workers: 2}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{
		"block": b.flow,
		"quick": func(r *workflow.Run) error {
			return r.Do("work", func(context.Context) error { quick.Add(1); return nil })
		},
	})
	start(t, e, "block", "a-1", nil)
	start(t, e, "block", "a-2", nil)
	start(t, e, "quick", "b-1", nil)
	start(t, e, "quick", "b-2", nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bg := tickInBackground(ctx, t, e, b.letGo)
	b.next(t)
	b.next(t)
	cancel()
	select {
	case <-bg.done:
		t.Fatal("Tick returned while two of its steps still ran")
	case <-time.After(5 * time.Millisecond):
	}
	b.letGo()
	if _, err := bg.result(t); !errors.Is(err, context.Canceled) {
		t.Errorf("Tick = %v, want context.Canceled", err)
	}
	wantStatus(t, e, "b-1", workflow.StatusPending)
	wantStatus(t, e, "b-2", workflow.StatusPending)
	if quick.Load() != 0 {
		t.Errorf("%d quick steps ran after the context ended, want 0", quick.Load())
	}
}

// Tick over N flat one-step runs lists the store twice and loads each run
// twice, whatever the number of workers: each run once in the first scan
// and once when its advance begins. A run that waits and is not due is
// read once per scan, so twice. The last scan reads no finished run.
func TestTickScanCostOfFlatRuns(t *testing.T) {
	const runs, sleeping = 24, 10
	for _, workers := range []int{1, 4, runs} {
		t.Run(fmt.Sprintf("%d workers", workers), func(t *testing.T) {
			store := newHookStore(t, t.TempDir())
			cfg := workflow.Config{Now: (&clock{now: t0}).Now, Workers: workers}
			e := newPoolEngine(t, store, cfg, map[string]workflow.Func{
				"step": oneStep, "sleep": sleeper,
			})
			for i := range sleeping {
				start(t, e, "sleep", fmt.Sprintf("sleep-%d", i), nil)
			}
			tick(t, e)
			for i := range runs {
				start(t, e, "step", fmt.Sprintf("run-%d", i), nil)
			}

			store.counts()
			store.listed()
			tick(t, e)
			loads, _ := store.counts()
			total := 0
			for _, k := range loads {
				total += k
			}
			want := 2*runs + 2*sleeping
			if lists := store.listed(); lists != 2 || total != want {
				t.Errorf("Tick listed the store %d times and made %d loads, want 2 and %d",
					lists, total, want)
			}
		})
	}
}

// Start, Resume, Cancel and Remove from other goroutines while a Tick
// call is busy with a long step: the running call advances each run they
// make due before that step ends, and returns once it ends.
func TestTickWithCallsFromOtherGoroutines(t *testing.T) {
	const n = 20
	b := newBlocker()
	cfg := workflow.Config{Now: (&clock{now: t0}).Now, Workers: 4}
	e := newEngineConfig(t, t.TempDir(), cfg, map[string]workflow.Func{
		"block": b.flow, "step": oneStep, "wait": waitsForGo,
	})
	start(t, e, "block", "slow", nil)
	for i := range n {
		start(t, e, "wait", fmt.Sprintf("doomed-%d", i), nil)
	}
	bg := tickInBackground(context.Background(), t, e, b.letGo)
	b.next(t)

	var wg sync.WaitGroup
	for i := range n {
		quick, waits, doomed := fmt.Sprintf("quick-%d", i), fmt.Sprintf("wait-%d", i),
			fmt.Sprintf("doomed-%d", i)
		wg.Go(func() {
			if _, err := e.Start("step", quick, nil); err != nil {
				t.Errorf("Start(%s): %v", quick, err)
			}
		})
		wg.Go(func() {
			if _, err := e.Start("wait", waits, nil); err != nil {
				t.Errorf("Start(%s): %v", waits, err)
			}
		})
		wg.Go(func() { retry(t, func() error { return e.Resume(waits, "go", "now") }) })
		wg.Go(func() {
			if err := e.Cancel(doomed, "stop"); err != nil {
				t.Errorf("Cancel(%s): %v", doomed, err)
			}
			retry(t, func() error { return e.Remove(doomed) })
		})
	}
	wg.Wait()
	for i := range n {
		for _, id := range []string{fmt.Sprintf("quick-%d", i), fmt.Sprintf("wait-%d", i)} {
			eventually(
				t,
				id+" completes while slow blocks",
				statusIs(e, id, workflow.StatusCompleted),
			)
		}
		if _, ok, err := e.Find(fmt.Sprintf("doomed-%d", i)); ok || err != nil {
			t.Errorf("doomed-%d: found %v, %v, want removed", i, ok, err)
		}
	}
	wantStatus(t, e, "slow", workflow.StatusRunning)

	b.letGo()
	if _, err := bg.result(t); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	wantStatus(t, e, "slow", workflow.StatusCompleted)
}

// retry calls fn until it returns nil, while it returns an error that
// wraps ErrNotFound or ErrInUse: a run not made yet, or one whose advance
// still runs.
func retry(t *testing.T, fn func() error) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := fn()
		if err == nil {
			return
		}
		if !errors.Is(err, workflow.ErrNotFound) && !errors.Is(err, workflow.ErrInUse) {
			t.Errorf("retry: %v", err)
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("retry: still %v after 5s", err)
			return
		}
		runtime.Gosched()
	}
}
