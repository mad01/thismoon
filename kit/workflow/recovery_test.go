package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
)

// hookStore is a FileStore that runs a func before the next Save of a run;
// an error from the func fails that Save. It can also fail the next Save
// of a run after the write lands. It counts the Loads and Saves of each
// run, and the Lists.
type hookStore struct {
	workflow.Store
	mu     sync.Mutex
	before map[string]func() error
	after  map[string]bool // fail the next Save once its write has landed
	loads  map[string]int
	saves  map[string]int
	lists  int
}

func newHookStore(t *testing.T, dir string) *hookStore {
	t.Helper()
	fs, err := workflow.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &hookStore{
		Store:  fs,
		before: map[string]func() error{},
		after:  map[string]bool{},
		loads:  map[string]int{},
		saves:  map[string]int{},
	}
}

func (s *hookStore) Load(id string) ([]byte, error) {
	s.mu.Lock()
	s.loads[id]++
	s.mu.Unlock()
	return s.Store.Load(id)
}

func (s *hookStore) Save(id string, data []byte) error {
	s.mu.Lock()
	fn, failAfter := s.before[id], s.after[id]
	delete(s.before, id)
	delete(s.after, id)
	s.saves[id]++
	s.mu.Unlock()
	if fn != nil {
		if err := fn(); err != nil {
			return err
		}
	}
	if err := s.Store.Save(id, data); err != nil {
		return err
	}
	if failAfter {
		return errors.New("sync of the store dir failed")
	}
	return nil
}

func (s *hookStore) List() ([]string, error) {
	s.mu.Lock()
	s.lists++
	s.mu.Unlock()
	return s.Store.List()
}

// listed returns how often the store was listed since the last call, and
// starts the count again.
func (s *hookStore) listed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.lists
	s.lists = 0
	return n
}

// counts returns how often each run was loaded and saved since the last
// call, and starts the counts again.
func (s *hookStore) counts() (loads, saves map[string]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	loads, saves = s.loads, s.saves
	s.loads, s.saves = map[string]int{}, map[string]int{}
	return loads, saves
}

// onNextSave runs fn before the next Save of the run id.
func (s *hookStore) onNextSave(id string, fn func() error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before[id] = fn
}

// failNextSave fails the next Save of the run id.
func (s *hookStore) failNextSave(id string) {
	s.onNextSave(id, func() error { return errors.New("disk full") })
}

// failNextSaveAfterWrite makes the next Save of the run id write the run
// and then return an error, like a failed sync after the rename landed.
func (s *hookStore) failNextSaveAfterWrite(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.after[id] = true
}

func newStoreEngine(
	t *testing.T,
	store workflow.Store,
	c *clock,
	flows map[string]workflow.Func,
) *workflow.Engine {
	t.Helper()
	e := workflow.New(store, workflow.Config{Now: c.Now})
	for name, fn := range flows {
		if err := e.Register(name, fn); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func TestBadRunFileDoesNotStopTheOthers(t *testing.T) {
	dir := t.TempDir()
	e := newEngine(t, dir, &clock{now: t0}, map[string]workflow.Func{
		"noop": func(*workflow.Run) error { return nil },
	})
	start(t, e, "noop", "good", nil)
	if err := os.WriteFile(filepath.Join(dir, "bad.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	runs, err := e.List()
	if len(runs) != 1 || runs[0].ID != "good" || err == nil ||
		!strings.Contains(err.Error(), "run bad") {
		t.Fatalf("List = %d runs, %v, want the good run and an error naming bad", len(runs), err)
	}
	if _, err := e.Tick(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "run bad") {
		t.Errorf("Tick = %v, want an error naming bad", err)
	}
	wantStatus(t, e, "good", workflow.StatusCompleted)
}

func TestNewFileStoreRemovesTempFiles(t *testing.T) {
	dir := t.TempDir()
	temp := filepath.Join(dir, ".run-1.json.123456")
	other := filepath.Join(dir, ".keep")
	for _, path := range []string{temp, other} {
		if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := workflow.NewFileStore(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(temp); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("temp file after NewFileStore: %v, want it removed", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("a file that is not a temp file: %v, want it kept", err)
	}
}

// parentOfKid starts the child kid and awaits it.
func parentOfKid(r *workflow.Run) error {
	if err := r.Start("kid", "kid", nil); err != nil {
		return err
	}
	return r.Await("kid")
}

func TestCancelIsSafeToRepeat(t *testing.T) {
	c := &clock{now: t0}
	store := newHookStore(t, t.TempDir())
	e := newStoreEngine(t, store, c, map[string]workflow.Func{
		"parent": parentOfKid,
		"kid": func(r *workflow.Run) error {
			_, _, err := workflow.WaitFor[string](r, "never", 0)
			return err
		},
	})
	start(t, e, "parent", "parent", nil)
	tick(t, e)
	wantStatus(t, e, "kid", workflow.StatusWaiting)

	store.failNextSave("kid") // the cascade stops short of the child
	if err := e.Cancel("parent", "stop"); err == nil {
		t.Fatal("Cancel whose cascade could not save the child: want an error")
	}
	wantStatus(t, e, "parent", workflow.StatusCancelled)
	wantStatus(t, e, "kid", workflow.StatusWaiting)

	if err := e.Cancel("parent", "stop"); err != nil {
		t.Fatalf("Cancel again: %v", err)
	}
	if in := info(t, e, "kid"); in.Status != workflow.StatusCancelled || in.Error != "stop" {
		t.Errorf("kid = %q, %q, want cancelled, stop", in.Status, in.Error)
	}
}

func TestChildOfCancelledParentIsCancelledOnAdvance(t *testing.T) {
	c := &clock{now: t0}
	kidSteps := 0
	store := newHookStore(t, t.TempDir())
	e := newStoreEngine(t, store, c, map[string]workflow.Func{
		"parent": parentOfKid,
		"kid": func(r *workflow.Run) error {
			return r.Do("work", func(context.Context) error { kidSteps++; return nil })
		},
	})
	start(t, e, "parent", "parent", nil)
	advance(t, e, "parent", workflow.StatusWaiting)
	wantStatus(t, e, "kid", workflow.StatusPending)

	store.failNextSave("kid")
	if err := e.Cancel("parent", "stop"); err == nil {
		t.Fatal("Cancel whose cascade could not save the child: want an error")
	}
	tick(t, e)
	if in := info(t, e, "kid"); in.Status != workflow.StatusCancelled || in.Error != "stop" {
		t.Errorf("kid = %q, %q, want cancelled, stop", in.Status, in.Error)
	}
	if kidSteps != 0 {
		t.Errorf("the child's step ran %d times under a cancelled parent", kidSteps)
	}
}

func TestChildStartedJustBeforeCancelIsCancelled(t *testing.T) {
	c := &clock{now: t0}
	kidSteps := 0
	store := newHookStore(t, t.TempDir())
	e := newStoreEngine(t, store, c, map[string]workflow.Func{
		"parent": parentOfKid,
		"kid": func(r *workflow.Run) error {
			return r.Do("work", func(context.Context) error { kidSteps++; return nil })
		},
	})
	start(t, e, "parent", "parent", nil)
	// Cancel the parent while Run.Start saves the child: the cascade looks
	// for children before the child is on disk.
	var cancelErr error
	store.onNextSave("kid", func() error {
		cancelErr = e.Cancel("parent", "stop")
		return nil
	})
	advance(t, e, "parent", workflow.StatusCancelled)
	if cancelErr != nil {
		t.Fatalf("Cancel: %v", cancelErr)
	}
	tick(t, e)
	if in := info(t, e, "kid"); in.Status != workflow.StatusCancelled || in.Error != "stop" {
		t.Errorf("kid = %q, %q, want cancelled, stop", in.Status, in.Error)
	}
	if kidSteps != 0 {
		t.Errorf("the child's step ran %d times", kidSteps)
	}
}

func TestFailedRunCancelsChildren(t *testing.T) {
	// setup's "fails" workflow starts kid and fails; with cutShort, the
	// cascade that follows cannot save kid.
	setup := func(t *testing.T, cutShort bool) (*workflow.Engine, *int) {
		kidSteps := 0
		store := newHookStore(t, t.TempDir())
		e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{
			"fails": func(r *workflow.Run) error {
				if err := r.Start("kid", "kid", nil); err != nil {
					return err
				}
				return r.Do("boom", func(context.Context) error {
					if cutShort {
						store.failNextSave("kid")
					}
					return workflow.Fatal(errors.New("boom"))
				})
			},
			"completes": func(r *workflow.Run) error { return r.Start("kid", "kid", nil) },
			"kid": func(r *workflow.Run) error {
				return r.Do("work", func(context.Context) error { kidSteps++; return nil })
			},
		})
		return e, &kidSteps
	}
	wantKidCancelled := func(t *testing.T, e *workflow.Engine, kidSteps *int) {
		t.Helper()
		tick(t, e)
		in := info(t, e, "kid")
		if in.Status != workflow.StatusCancelled ||
			!strings.Contains(in.Error, "run parent failed") {
			t.Errorf("kid = %q, %q, want cancelled naming the failed parent", in.Status, in.Error)
		}
		if *kidSteps != 0 {
			t.Errorf("the child's step ran %d times under a failed parent", *kidSteps)
		}
	}

	t.Run("its unfinished children are cancelled", func(t *testing.T) {
		e, kidSteps := setup(t, false)
		start(t, e, "fails", "parent", nil)
		advance(t, e, "parent", workflow.StatusFailed)
		wantKidCancelled(t, e, kidSteps)
	})

	t.Run("a cascade cut short ends on the child's advance", func(t *testing.T) {
		e, kidSteps := setup(t, true)
		start(t, e, "fails", "parent", nil)
		if status, err := e.Advance(context.Background(), "parent"); err == nil ||
			status != workflow.StatusFailed {
			t.Fatalf("Advance = %q, %v, want failed and the cascade's error", status, err)
		}
		wantStatus(t, e, "kid", workflow.StatusPending)
		wantKidCancelled(t, e, kidSteps)
	})

	t.Run("a completed run leaves its children", func(t *testing.T) {
		e, kidSteps := setup(t, false)
		start(t, e, "completes", "parent", nil)
		advance(t, e, "parent", workflow.StatusCompleted)
		tick(t, e)
		if wantStatus(t, e, "kid", workflow.StatusCompleted); *kidSteps != 1 {
			t.Errorf("the child's step ran %d times, want 1", *kidSteps)
		}
	})
}

func TestStepErrorIsTheSameOnReplay(t *testing.T) {
	c := &clock{now: t0}
	errBad := errors.New("bad input")
	var seen []string
	e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
		"parse": func(r *workflow.Run) error {
			err := r.Do("parse", func(context.Context) error { return workflow.Fatal(errBad) })
			var stepErr *workflow.StepError
			named := errors.As(err, &stepErr) && stepErr.Name == "parse"
			seen = append(seen, fmt.Sprintf("as=%v is=%v %v", named, errors.Is(err, errBad), err))
			return r.Sleep("nap", time.Hour)
		},
	})
	start(t, e, "parse", "run-1", nil)
	advance(t, e, "run-1", workflow.StatusWaiting)
	c.Add(time.Hour)
	advance(t, e, "run-1", workflow.StatusCompleted)

	want := `as=true is=false workflow: step "parse" failed: bad input`
	if len(seen) != 2 || seen[0] != want || seen[1] != want {
		t.Errorf("step error on the first advance and the replay = %q, want %q twice", seen, want)
	}
}

func TestPanicFailsTheRun(t *testing.T) {
	e := newEngine(t, t.TempDir(), &clock{now: t0}, map[string]workflow.Func{
		"boom": func(*workflow.Run) error { panic("kaboom") },
	})
	start(t, e, "boom", "run-1", nil)
	advance(t, e, "run-1", workflow.StatusFailed)
	if msg := info(t, e, "run-1").Error; !strings.Contains(msg, "kaboom") {
		t.Errorf("error = %q, want the panic text", msg)
	}
}

func TestFailedSaveLeavesRunToAdvanceAgain(t *testing.T) {
	c := &clock{now: t0}
	store := newHookStore(t, t.TempDir())
	e := newStoreEngine(t, store, c, map[string]workflow.Func{
		"work": func(r *workflow.Run) error {
			return r.Do("work", func(context.Context) error {
				store.failNextSave("run-1") // the save of this step's result
				return nil
			})
		},
	})
	start(t, e, "work", "run-1", nil)
	if status, err := e.Advance(context.Background(), "run-1"); err == nil ||
		status != workflow.StatusRunning {
		t.Fatalf("Advance with a failed save = %q, %v, want running and an error", status, err)
	}
	if in := info(t, e, "run-1"); in.Status != workflow.StatusRunning || in.Error != "" {
		t.Fatalf("run after a failed save = %q, %q, want running, no error", in.Status, in.Error)
	}
	advance(t, e, "run-1", workflow.StatusCompleted)
}

func TestTickNamesTheRunsItCouldNotAdvance(t *testing.T) {
	store := newHookStore(t, t.TempDir())
	e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{
		"noop": func(*workflow.Run) error { return nil },
	})
	start(t, e, "noop", "run-1", nil)
	store.failNextSave("run-1") // an error that does not name the run
	next, err := e.Tick(context.Background())
	if err == nil || !strings.Contains(err.Error(), "run-1") {
		t.Errorf("Tick = %v, %v, want an error naming run-1", next, err)
	}
	tick(t, e)
	wantStatus(t, e, "run-1", workflow.StatusCompleted)
}

func TestSavedStepDoesNotRunAgainInNewEngine(t *testing.T) {
	dir := t.TempDir()
	c := &clock{now: t0}
	var mu sync.Mutex
	work := 0
	doWork := func(r *workflow.Run) error {
		return r.Do("work", func(context.Context) error {
			mu.Lock()
			defer mu.Unlock()
			work++
			return nil
		})
	}
	// The first engine's advance never ends, like a process that died
	// after the step's result was saved.
	stepped, hang := make(chan struct{}), make(chan struct{})
	first := newEngine(t, dir, c, map[string]workflow.Func{
		"job": func(r *workflow.Run) error {
			if err := doWork(r); err != nil {
				return err
			}
			close(stepped)
			<-hang
			return errors.New("the process is gone")
		},
	})
	start(t, first, "job", "run-1", nil)
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		_, _ = first.Advance(context.Background(), "run-1")
	}()
	t.Cleanup(func() { close(hang); <-gone })
	<-stepped

	second := newEngine(t, dir, c, map[string]workflow.Func{"job": doWork})
	advance(t, second, "run-1", workflow.StatusCompleted)
	mu.Lock()
	defer mu.Unlock()
	if work != 1 {
		t.Errorf("the saved step ran %d times, want 1", work)
	}
}

func TestAdvanceLeavesWaitingRunThatIsNotDue(t *testing.T) {
	c := &clock{now: t0}
	calls := 0
	e := newEngine(t, t.TempDir(), c, map[string]workflow.Func{
		"nap": func(r *workflow.Run) error {
			calls++
			return r.Sleep("nap", time.Hour)
		},
	})
	start(t, e, "nap", "run-1", nil)
	advance(t, e, "run-1", workflow.StatusWaiting)
	advance(t, e, "run-1", workflow.StatusWaiting)
	if in := info(t, e, "run-1"); calls != 1 || !in.WakeAt.Equal(t0.Add(time.Hour)) {
		t.Errorf("after an Advance before the wake time: calls %d, wake %v, want 1, %v",
			calls, in.WakeAt, t0.Add(time.Hour))
	}
	c.Add(time.Hour)
	advance(t, e, "run-1", workflow.StatusCompleted)
}

func TestFailedSaveReportsTheStatusOnDisk(t *testing.T) {
	store := newHookStore(t, t.TempDir())
	e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{
		"noop": func(*workflow.Run) error { return nil },
	})
	start(t, e, "noop", "run-1", nil)

	store.failNextSave("run-1") // the save that marks the run running
	if status, err := e.Advance(context.Background(), "run-1"); err == nil ||
		status != workflow.StatusPending {
		t.Errorf("Advance whose first save failed = %q, %v, want pending and an error", status, err)
	}
	wantStatus(t, e, "run-1", workflow.StatusPending)

	// The save that marks it running lands; the one that completes it fails.
	store.onNextSave("run-1", func() error {
		store.failNextSave("run-1")
		return nil
	})
	if status, err := e.Advance(context.Background(), "run-1"); err == nil ||
		status != workflow.StatusRunning {
		t.Errorf("Advance whose last save failed = %q, %v, want running and an error", status, err)
	}
	wantStatus(t, e, "run-1", workflow.StatusRunning)
	advance(t, e, "run-1", workflow.StatusCompleted)
}

func TestTickReadsAFinishedRunOnce(t *testing.T) {
	dir := t.TempDir()
	c := &clock{now: t0}
	flows := map[string]workflow.Func{"noop": func(*workflow.Run) error { return nil }}
	ticksReadNothing := func(store *hookStore, e *workflow.Engine) {
		t.Helper()
		store.counts()
		tick(t, e)
		if loads, _ := store.counts(); len(loads) != 0 {
			t.Errorf("a Tick over finished runs loaded %v, want none", loads)
		}
	}

	store := newHookStore(t, dir)
	first := newStoreEngine(t, store, c, flows)
	for i := range 20 {
		start(t, first, "noop", fmt.Sprintf("run-%d", i), nil)
	}
	tick(t, first)
	ticksReadNothing(store, first) // it saved them finished

	store = newHookStore(t, dir)
	second := newStoreEngine(t, store, c, flows)
	tick(t, second) // it reads each finished run once
	ticksReadNothing(store, second)
}

func TestValueIsTakenOnceAcrossACrash(t *testing.T) {
	dir := t.TempDir()
	store := newHookStore(t, dir)
	var seen []string
	e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{
		"ask": func(r *workflow.Run) error {
			v, _, err := workflow.WaitFor[string](r, "reply", 0)
			if err != nil {
				return err
			}
			seen = append(seen, v)
			return r.Do("after", func(context.Context) error {
				if len(seen) == 1 {
					// The process dies right after WaitFor saved the take: no
					// later save of this advance lands.
					store.onNextSave("run-1", func() error {
						store.failNextSave("run-1")
						return errors.New("the process died")
					})
				}
				return nil
			})
		},
	})
	start(t, e, "ask", "run-1", nil)
	resume(t, e, "run-1", "reply", "once")
	if _, err := e.Advance(context.Background(), "run-1"); err == nil {
		t.Fatal("Advance whose saves after the take failed: want an error")
	}
	advance(t, e, "run-1", workflow.StatusCompleted)

	if len(seen) != 2 || seen[0] != "once" || seen[1] != "once" {
		t.Errorf("WaitFor on the advance and its replay = %q, want once twice", seen)
	}
	data, err := os.ReadFile(filepath.Join(dir, "run-1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Inbox map[string]json.RawMessage `json:"inbox"`
	}
	if err := json.Unmarshal(data, &saved); err != nil || len(saved.Inbox) != 0 {
		t.Errorf("the run's saved inbox = %v, %v, want empty", saved.Inbox, err)
	}
}

func TestWaitAndResumeReadNoOtherRun(t *testing.T) {
	store := newHookStore(t, t.TempDir())
	e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{
		"noop": func(*workflow.Run) error { return nil },
		"wait": func(r *workflow.Run) error {
			_, _, err := workflow.WaitFor[string](r, "approve", 0)
			return err
		},
	})
	for i := range 50 {
		start(t, e, "noop", fmt.Sprintf("done-%d", i), nil)
	}
	tick(t, e)

	start(t, e, "wait", "waits", nil)
	store.counts()
	advance(t, e, "waits", workflow.StatusWaiting)
	resume(t, e, "waits", "approve", "yes")
	advance(t, e, "waits", workflow.StatusCompleted)
	if loads, _ := store.counts(); len(loads) != 1 || loads["waits"] == 0 {
		t.Errorf("a WaitFor and a Resume loaded runs %v, want only waits", loads)
	}
}

func TestOrphansBelowACancelledRunEndInOneTick(t *testing.T) {
	store := newHookStore(t, t.TempDir())
	e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{
		"root": chain("root", "mid"),
		"mid":  chain("mid", "leaf"),
		"leaf": func(r *workflow.Run) error {
			_, _, err := workflow.WaitFor[string](r, "never", 0)
			return err
		},
	})
	start(t, e, "root", "root", nil)
	tick(t, e)
	wantStatus(t, e, "leaf", workflow.StatusWaiting)

	// The process dies after it saves root: the cascade saves no child.
	store.failNextSave("mid")
	store.failNextSave("leaf")
	if err := e.Cancel("root", "stop"); err == nil {
		t.Fatal("Cancel whose cascade could not save the children: want an error")
	}
	wantStatus(t, e, "mid", workflow.StatusWaiting)

	tick(t, e)
	for _, id := range []string{"mid", "leaf"} {
		if in := info(t, e, id); in.Status != workflow.StatusCancelled || in.Error != "stop" {
			t.Errorf("run %q = %q, %q, want cancelled, stop", id, in.Status, in.Error)
		}
	}
}

func TestFailedFlatRunsReadNoOtherRun(t *testing.T) {
	const n = 30
	store := newHookStore(t, t.TempDir())
	e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{
		"noop":  func(*workflow.Run) error { return nil },
		"fails": func(*workflow.Run) error { return errors.New("boom") },
	})
	for i := range n {
		start(t, e, "noop", fmt.Sprintf("done-%d", i), nil)
	}
	tick(t, e)
	for i := range n {
		start(t, e, "fails", fmt.Sprintf("fail-%d", i), nil)
	}

	store.counts()
	tick(t, e)
	loads, _ := store.counts()
	total := 0
	for id, k := range loads {
		if strings.HasPrefix(id, "done-") {
			t.Errorf("a Tick of failing runs loaded the finished run %s %d times", id, k)
		}
		total += k
	}
	if total > 3*n {
		t.Errorf("%d runs that failed in one Tick made %d loads, want at most %d", n, total, 3*n)
	}
	wantStatus(t, e, "fail-0", workflow.StatusFailed)
}

func TestCascadeCancelsChildrenAndReadsNoFinishedOne(t *testing.T) {
	// The parent starts two children, awaits kid-done, then waits for "go"
	// and fails; kid-wait waits for good.
	flows := map[string]workflow.Func{
		"parent": func(r *workflow.Run) error {
			for _, id := range []string{"kid-done", "kid-wait"} {
				if err := r.Start(id, id, nil); err != nil {
					return err
				}
			}
			if err := r.Await("kid-done"); err != nil {
				return err
			}
			if _, _, err := workflow.WaitFor[string](r, "go", 0); err != nil {
				return err
			}
			return errors.New("boom")
		},
		"kid-done": func(*workflow.Run) error { return nil },
		"kid-wait": func(r *workflow.Run) error {
			_, _, err := workflow.WaitFor[string](r, "never", 0)
			return err
		},
	}
	// setup leaves kid-done completed and the others waiting, in a new
	// Engine when restart is set.
	setup := func(t *testing.T, restart bool) (*workflow.Engine, *hookStore) {
		t.Helper()
		dir := t.TempDir()
		store := newHookStore(t, dir)
		e := newStoreEngine(t, store, &clock{now: t0}, flows)
		start(t, e, "parent", "parent", nil)
		tick(t, e)
		wantStatus(t, e, "kid-done", workflow.StatusCompleted)
		wantStatus(t, e, "kid-wait", workflow.StatusWaiting)
		if restart {
			store = newHookStore(t, dir)
			e = newStoreEngine(t, store, &clock{now: t0}, flows)
		}
		return e, store
	}

	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("Cancel, restart %v", restart), func(t *testing.T) {
			e, store := setup(t, restart)
			store.counts()
			if err := e.Cancel("parent", "stop"); err != nil {
				t.Fatal(err)
			}
			// A new Engine reads a finished run once; the first one saved it.
			reads := 0
			if restart {
				reads = 1
			}
			if loads, _ := store.counts(); loads["kid-done"] > reads {
				t.Errorf("Cancel loaded the finished kid-done %d times, want at most %d",
					loads["kid-done"], reads)
			}
			if in := info(t, e, "kid-wait"); in.Status != workflow.StatusCancelled ||
				in.Error != "stop" {
				t.Errorf("kid-wait = %q, %q, want cancelled, stop", in.Status, in.Error)
			}
		})

		t.Run(fmt.Sprintf("failure, restart %v", restart), func(t *testing.T) {
			e, _ := setup(t, restart)
			resume(t, e, "parent", "go", "now")
			advance(t, e, "parent", workflow.StatusFailed)
			in := info(t, e, "kid-wait")
			if in.Status != workflow.StatusCancelled ||
				!strings.Contains(in.Error, "run parent failed") {
				t.Errorf(
					"kid-wait = %q, %q, want cancelled naming the failed parent",
					in.Status,
					in.Error,
				)
			}
		})
	}
}

func TestResumeWhoseSaveFailsDuringAnAdvance(t *testing.T) {
	// An error from Resume means send again; the value may still arrive.
	cases := map[string]func(*hookStore){
		"the write landed":    func(s *hookStore) { s.failNextSaveAfterWrite("run-1") },
		"nothing was written": func(s *hookStore) { s.failNextSave("run-1") },
	}
	for name, failSave := range cases {
		t.Run(name, func(t *testing.T) {
			store := newHookStore(t, t.TempDir())
			inside, release := make(chan struct{}), make(chan struct{})
			got := ""
			e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{
				"ask": func(r *workflow.Run) error {
					err := r.Do("first", func(context.Context) error {
						close(inside)
						<-release
						return nil
					})
					if err != nil {
						return err
					}
					got, _, err = workflow.WaitFor[string](r, "reply", 0)
					return err
				},
			})
			start(t, e, "ask", "run-1", nil)
			type result struct {
				status workflow.Status
				err    error
			}
			done := make(chan result)
			go func() {
				status, err := e.Advance(context.Background(), "run-1")
				done <- result{status, err}
			}()
			<-inside
			failSave(store)
			if err := e.Resume("run-1", "reply", "yes"); err == nil {
				t.Error("Resume whose save failed: want an error")
			}
			close(release)
			if res := <-done; res.err != nil || res.status != workflow.StatusCompleted ||
				got != "yes" {
				t.Errorf("Advance = %q, %v, with %q, want completed, nil, with yes",
					res.status, res.err, got)
			}
		})
	}
}

func TestReusedIDRunsAfterItsFileIsRemoved(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	e := newEngine(t, dir, &clock{now: t0}, map[string]workflow.Func{
		"count": func(*workflow.Run) error { calls++; return nil },
	})
	start(t, e, "count", "run-1", nil)
	tick(t, e)
	if err := os.Remove(filepath.Join(dir, "run-1.json")); err != nil {
		t.Fatal(err)
	}
	start(t, e, "count", "run-1", nil)
	tick(t, e)
	if wantStatus(t, e, "run-1", workflow.StatusCompleted); calls != 2 {
		t.Errorf("the workflow ran %d times, want 2", calls)
	}
}
