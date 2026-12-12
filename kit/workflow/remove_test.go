package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
)

// removeStore is a hookStore that counts the Deletes of each run, can fail
// the next Delete of a run before it deletes or after, as a failed sync of
// the directory would, and can run a func once after the next List, or
// after the next Load of a run, as a Remove that lands between two reads
// would.
type removeStore struct {
	*hookStore
	hooks      sync.Mutex
	failDelete map[string]bool
	failSync   map[string]bool
	deletes    map[string]int
	afterLoad  map[string]func()
	afterList  func()
}

func newRemoveStore(t *testing.T, dir string) *removeStore {
	t.Helper()
	return &removeStore{
		hookStore:  newHookStore(t, dir),
		failDelete: map[string]bool{},
		failSync:   map[string]bool{},
		deletes:    map[string]int{},
		afterLoad:  map[string]func(){},
	}
}

func (s *removeStore) Delete(id string) error {
	s.hooks.Lock()
	fail, failSync := s.failDelete[id], s.failSync[id]
	delete(s.failDelete, id)
	delete(s.failSync, id)
	s.deletes[id]++
	s.hooks.Unlock()
	if fail {
		return errors.New("disk gone")
	}
	if err := s.hookStore.Delete(id); err != nil {
		return err
	}
	if failSync {
		return errors.New("sync of the store dir failed")
	}
	return nil
}

func (s *removeStore) Load(id string) ([]byte, error) {
	data, err := s.hookStore.Load(id)
	s.hooks.Lock()
	fn := s.afterLoad[id]
	delete(s.afterLoad, id)
	s.hooks.Unlock()
	if fn != nil {
		fn()
	}
	return data, err
}

func (s *removeStore) List() ([]string, error) {
	ids, err := s.hookStore.List()
	s.hooks.Lock()
	fn := s.afterList
	s.afterList = nil
	s.hooks.Unlock()
	if fn != nil {
		fn()
	}
	return ids, err
}

// deleteBehind deletes the run id from the store under the Engine, as a
// Remove in another goroutine would.
func (s *removeStore) deleteBehind(t *testing.T, id string) {
	t.Helper()
	if err := s.hookStore.Delete(id); err != nil {
		t.Error(err)
	}
}

func noop(*workflow.Run) error { return nil }

func sleeper(r *workflow.Run) error { return r.Sleep("nap", time.Minute) }

// parentOfDouble starts the child kid of double with the run's input and
// saves the child's output as its own.
func parentOfDouble(r *workflow.Run) error {
	var n int
	if err := r.Input(&n); err != nil {
		return err
	}
	if err := r.Start("double", "kid", n); err != nil {
		return err
	}
	out, err := workflow.Await[int](r, "kid")
	if err != nil {
		return err
	}
	return r.SetOutput(out)
}

// wantRemove checks that Remove(id) returns nil when want is nil, and
// otherwise an error that wraps want.
func wantRemove(t *testing.T, e *workflow.Engine, id string, want error) {
	t.Helper()
	err := e.Remove(id)
	if (want == nil && err != nil) || (want != nil && !errors.Is(err, want)) {
		t.Fatalf("Remove(%q) = %v, want %v", id, err, want)
	}
}

// wantGone checks that neither the Engine nor the store directory dir
// holds the run id.
func wantGone(t *testing.T, e *workflow.Engine, dir, id string) {
	t.Helper()
	if _, ok, err := e.Find(id); ok || err != nil {
		t.Fatalf("Find(%q) = %v, %v, want false, nil", id, ok, err)
	}
	if _, err := os.Stat(filepath.Join(dir, id+".json")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("file of run %q: %v, want it gone", id, err)
	}
}

// wantRefused checks that Remove(id) refuses the run with ErrInUse and
// leaves it as it was.
func wantRefused(t *testing.T, e *workflow.Engine, id string) {
	t.Helper()
	before := info(t, e, id)
	wantRemove(t, e, id, workflow.ErrInUse)
	if after := info(t, e, id); !reflect.DeepEqual(after, before) {
		t.Fatalf("run %q after a refused Remove = %+v, want %+v", id, after, before)
	}
}

func TestRemoveFinishedRuns(t *testing.T) {
	dir := t.TempDir()
	e := newEngine(t, dir, &clock{now: t0}, map[string]workflow.Func{
		"ok":    noop,
		"fail":  func(*workflow.Run) error { return errors.New("boom") },
		"sleep": sleeper,
	})
	start(t, e, "ok", "done", nil)
	start(t, e, "fail", "failed", nil)
	start(t, e, "sleep", "stopped", nil)
	tick(t, e)
	if err := e.Cancel("stopped", "stop"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id   string
		want workflow.Status
	}{
		{"done", workflow.StatusCompleted},
		{"failed", workflow.StatusFailed},
		{"stopped", workflow.StatusCancelled},
	} {
		wantStatus(t, e, tc.id, tc.want)
		wantRemove(t, e, tc.id, nil)
		wantGone(t, e, dir, tc.id)
	}
	if runs, err := e.List(); len(runs) != 0 || err != nil {
		t.Errorf("List = %v, %v, want no runs", runs, err)
	}
}

func TestRemoveRefusesUnfinishedRuns(t *testing.T) {
	dir := t.TempDir()
	store := newHookStore(t, dir)
	entered, release := make(chan struct{}), make(chan struct{})
	e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{
		"sleep": sleeper,
		"crash": func(r *workflow.Run) error {
			store.failNextSave(r.ID()) // the save of its end, as a crash would
			return nil
		},
		"block": func(r *workflow.Run) error {
			return r.Do("block", func(context.Context) error {
				entered <- struct{}{}
				<-release
				return nil
			})
		},
	})

	start(t, e, "sleep", "pending", nil)
	wantRefused(t, e, "pending")

	start(t, e, "sleep", "waiting", nil)
	advance(t, e, "waiting", workflow.StatusWaiting)
	wantRefused(t, e, "waiting")

	start(t, e, "crash", "crashed", nil)
	if status, err := e.Advance(context.Background(), "crashed"); status != workflow.StatusRunning ||
		err == nil {
		t.Fatalf("Advance with a failed save = %q, %v, want running and an error", status, err)
	}
	wantRefused(t, e, "crashed")

	// An advance under way: running on disk, and then cancelled on disk
	// while its step still runs. A delete then would be undone by the
	// advance's last save.
	for _, tc := range []struct {
		id     string
		cancel bool
		want   workflow.Status
	}{
		{"block-running", false, workflow.StatusCompleted},
		{"block-cancelled", true, workflow.StatusCancelled},
	} {
		start(t, e, "block", tc.id, nil)
		done := make(chan workflow.Status)
		go func() {
			status, _ := e.Advance(context.Background(), tc.id)
			done <- status
		}()
		<-entered
		if tc.cancel {
			if err := e.Cancel(tc.id, "stop"); err != nil {
				t.Fatal(err)
			}
		}
		wantRefused(t, e, tc.id)
		release <- struct{}{}
		if status := <-done; status != tc.want {
			t.Fatalf("Advance(%q) = %q, want %q", tc.id, status, tc.want)
		}
		wantRemove(t, e, tc.id, nil)
		wantGone(t, e, dir, tc.id)
	}
}

func TestRemoveRefusesChildOfUnfinishedParent(t *testing.T) {
	dir := t.TempDir()
	e := newEngine(t, dir, &clock{now: t0}, map[string]workflow.Func{
		"parent": parentOfDouble,
		"double": double,
	})
	start(t, e, "parent", "parent", 21)
	advance(t, e, "parent", workflow.StatusWaiting)
	advance(t, e, "kid", workflow.StatusCompleted)
	wantRefused(t, e, "kid") // the parent still awaits it

	advance(t, e, "parent", workflow.StatusCompleted)
	wantOutput(t, e, "parent", "42")
	wantRemove(t, e, "kid", nil)
	wantGone(t, e, dir, "kid")
	wantOutput(t, e, "parent", "42")
}

// A parent is removed after its children: a new run under the parent's
// id must not take the old child, and its output, for its own.
func TestRemoveParentAfterItsChildren(t *testing.T) {
	dir := t.TempDir()
	e := newEngine(t, dir, &clock{now: t0}, map[string]workflow.Func{
		"parent": parentOfDouble,
		"double": double,
	})
	start(t, e, "parent", "parent", 1)
	tick(t, e)
	wantOutput(t, e, "parent", "2")
	wantOutput(t, e, "kid", "2")

	wantRefused(t, e, "parent") // its finished child is still in the store
	wantRemove(t, e, "kid", nil)
	wantRemove(t, e, "parent", nil)
	wantGone(t, e, dir, "parent")

	start(t, e, "parent", "parent", 5)
	tick(t, e)
	wantOutput(t, e, "kid", "10")
	wantOutput(t, e, "parent", "10")
}

// A cancelled parent whose record does not note its child, because the
// save after Run.Start failed, is still not removed before the child: the
// orphan rule must still cancel that child.
// Cancel lands while Run.Start saves the child, and the advance's last save
// of the parent fails: the parent's note of its child, saved before the
// child, still keeps Remove from freeing the parent's id.
func TestRemoveCancelledParentWhoseChildStartedDuringCancel(t *testing.T) {
	dir := t.TempDir()
	kidSteps := 0
	store := newHookStore(t, dir)
	e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{
		"parent": parentOfKid,
		"kid": func(r *workflow.Run) error {
			return r.Do("work", func(context.Context) error { kidSteps++; return nil })
		},
	})
	start(t, e, "parent", "parent", nil)
	var cancelErr error
	store.onNextSave("kid", func() error {
		cancelErr = e.Cancel("parent", "stop") // saves the parent as loaded, with its note
		store.failNextSave("parent")           // the advance's last save
		return nil
	})
	if status, err := e.Advance(context.Background(), "parent"); status != workflow.StatusCancelled ||
		err == nil {
		t.Fatalf("Advance = %q, %v, want cancelled and the failed save", status, err)
	}
	if cancelErr != nil {
		t.Fatalf("Cancel: %v", cancelErr)
	}
	wantStatus(t, e, "kid", workflow.StatusPending)
	wantRefused(t, e, "parent")

	tick(t, e)
	if in := info(t, e, "kid"); in.Status != workflow.StatusCancelled || in.Error != "stop" {
		t.Errorf("kid = %q, %q, want cancelled, stop", in.Status, in.Error)
	}
	if kidSteps != 0 {
		t.Errorf("the child's step ran %d times under a cancelled parent", kidSteps)
	}
	wantRemove(t, e, "kid", nil)
	wantRemove(t, e, "parent", nil)
}

func TestRemovedIDIsFreeAgain(t *testing.T) {
	dir := t.TempDir()
	c := &clock{now: t0}
	flows := map[string]workflow.Func{"double": double}
	e := newEngine(t, dir, c, flows)
	start(t, e, "double", "run-1", 1)
	tick(t, e)
	wantOutput(t, e, "run-1", "2")

	wantRemove(t, e, "run-1", nil)
	start(t, e, "double", "run-1", 2)
	if in := info(t, e, "run-1"); in.Status != workflow.StatusPending || len(in.Output) != 0 {
		t.Fatalf("new run = %q with output %s, want pending with none", in.Status, in.Output)
	}
	tick(t, e)
	wantOutput(t, e, "run-1", "4")

	wantRemove(t, e, "run-1", nil)
	second := newEngine(t, dir, c, flows)
	wantGone(t, second, dir, "run-1")
	start(t, second, "double", "run-1", 3)
	tick(t, second)
	wantOutput(t, second, "run-1", "6")
}

func TestTickAfterRemove(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	store := newHookStore(t, dir)
	e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{
		"count": func(*workflow.Run) error { calls++; return nil },
	})
	start(t, e, "count", "run-1", nil)
	tick(t, e)
	wantRemove(t, e, "run-1", nil)

	store.counts()
	tick(t, e)
	if loads, saves := store.counts(); loads["run-1"] != 0 || saves["run-1"] != 0 {
		t.Errorf("Tick after Remove loaded run-1 %d times and saved it %d times, want 0",
			loads["run-1"], saves["run-1"])
	}
	wantGone(t, e, dir, "run-1")

	start(t, e, "count", "run-1", nil)
	tick(t, e)
	if wantStatus(t, e, "run-1", workflow.StatusCompleted); calls != 2 {
		t.Errorf("the workflow ran %d times, want 2", calls)
	}
}

func TestRemoveUnknownID(t *testing.T) {
	dir := t.TempDir()
	e := newEngine(t, dir, &clock{now: t0}, map[string]workflow.Func{"noop": noop})
	wantRemove(t, e, "never", workflow.ErrNotFound)

	start(t, e, "noop", "run-1", nil)
	tick(t, e)
	wantRemove(t, e, "run-1", nil)
	wantRemove(t, e, "run-1", workflow.ErrNotFound)
	wantRemove(t, e, "run-1", workflow.ErrNotFound)

	if err := e.Remove("Not/Valid"); err == nil || errors.Is(err, workflow.ErrNotFound) {
		t.Errorf("Remove of an invalid id = %v, want an error that is not ErrNotFound", err)
	}
}

func TestFailedDeleteKeepsTheRun(t *testing.T) {
	dir := t.TempDir()
	store := newRemoveStore(t, dir)
	e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{"noop": noop})
	start(t, e, "noop", "run-1", nil)
	tick(t, e)

	store.failDelete["run-1"] = true
	err := e.Remove("run-1")
	if err == nil || errors.Is(err, workflow.ErrInUse) || errors.Is(err, workflow.ErrNotFound) {
		t.Fatalf("Remove with a failed delete = %v, want the store's error", err)
	}
	wantStatus(t, e, "run-1", workflow.StatusCompleted)

	store.counts()
	tick(t, e) // the Engine still knows the run has finished
	if loads, _ := store.counts(); loads["run-1"] != 0 {
		t.Errorf("Tick after a failed Remove loaded run-1 %d times, want 0", loads["run-1"])
	}
	wantRemove(t, e, "run-1", nil)
	wantGone(t, e, dir, "run-1")
}

func TestListAndTickSkipARunRemovedMidRead(t *testing.T) {
	dir := t.TempDir()
	store := newRemoveStore(t, dir)
	e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{
		"noop":  noop,
		"sleep": sleeper,
	})
	start(t, e, "noop", "a", nil)
	start(t, e, "noop", "b", nil)
	tick(t, e)

	store.afterList = func() { store.deleteBehind(t, "b") } // between the list and the read
	runs, err := e.List()
	if len(runs) != 1 || runs[0].ID != "a" || err != nil {
		t.Fatalf("List = %v, %v, want run a and no error", runs, err)
	}

	start(t, e, "sleep", "c", nil)
	store.afterLoad["c"] = func() { store.deleteBehind(t, "c") } // between the scan and the advance
	tick(t, e)
	wantGone(t, e, dir, "c")
}

// allow returns nil when err is nil or wraps one of ok, and err otherwise.
func allow(err error, ok ...error) error {
	for _, target := range ok {
		if errors.Is(err, target) {
			return nil
		}
	}
	return err
}

// Remove races Start, Advance, Resume, Cancel and Tick on the same runs.
// Each Start that makes a run and each Remove that deletes one is counted,
// so a run that two calls made at once, or that a late save brought back
// after its Remove, shows as a count that does not match the store.
func TestRemoveRaces(t *testing.T) {
	const ids, workers, rounds = 3, 6, 20
	e := newEngine(t, t.TempDir(), &clock{now: t0}, map[string]workflow.Func{
		"wait": func(r *workflow.Run) error {
			_, _, err := workflow.WaitFor[int](r, "go", 0)
			return err
		},
	})
	ctx := context.Background()
	var made, removed [ids]atomic.Int32
	ops := []func(n int, id string) error{
		func(n int, id string) error {
			ok, err := e.Start("wait", id, nil)
			if ok {
				made[n].Add(1)
			}
			return err
		},
		func(_ int, id string) error {
			_, err := e.Advance(ctx, id)
			return allow(err, workflow.ErrNotFound)
		},
		func(_ int, id string) error {
			return allow(e.Resume(id, "go", 1), workflow.ErrNotFound, workflow.ErrFinished)
		},
		func(_ int, id string) error {
			return allow(e.Cancel(id, "stop"), workflow.ErrNotFound, workflow.ErrFinished)
		},
		func(n int, id string) error {
			err := e.Remove(id)
			if err == nil {
				removed[n].Add(1)
			}
			return allow(err, workflow.ErrNotFound, workflow.ErrInUse)
		},
		func(int, string) error {
			_, err := e.Tick(ctx)
			return err
		},
	}

	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for r := range rounds {
				for n := range ids {
					op := ops[(w+r+n)%len(ops)]
					if err := op(n, fmt.Sprintf("run-%d", n)); err != nil {
						t.Errorf("worker %d: %v", w, err)
					}
				}
			}
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("the calls did not end: a deadlock")
	}

	for n := range ids {
		id := fmt.Sprintf("run-%d", n)
		_, ok, err := e.Find(id)
		live := made[n].Load() - removed[n].Load()
		if err != nil || (live != 0 && live != 1) || ok != (live == 1) {
			t.Fatalf("%s: made %d, removed %d, found %v, %v: want one run per made and not removed",
				id, made[n].Load(), removed[n].Load(), ok, err)
		}
		if ok {
			if err := allow(e.Cancel(id, "end"), workflow.ErrFinished); err != nil {
				t.Fatal(err)
			}
			wantRemove(t, e, id, nil)
		}
	}
	if runs := tick(t, e); !runs.IsZero() {
		t.Errorf("Tick over no runs = %v, want zero", runs)
	}
}

func TestRemoveAgainSyncsADeleteWhoseSyncFailed(t *testing.T) {
	store := newRemoveStore(t, t.TempDir())
	e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{"noop": noop})
	start(t, e, "noop", "run-1", nil)
	tick(t, e)

	store.failSync["run-1"] = true
	err := e.Remove("run-1")
	if err == nil || errors.Is(err, workflow.ErrNotFound) {
		t.Fatalf("Remove whose sync failed = %v, want the store's error", err)
	}
	wantRemove(t, e, "run-1", workflow.ErrNotFound)
	if n := store.deletes["run-1"]; n != 2 {
		t.Errorf("the store deleted run-1 %d times, want 2: the repeat syncs again", n)
	}
}

// A List that read a finished run before a Remove and a new Start of its
// id must not note the new run as finished.
func TestReusedIDAfterAStaleRead(t *testing.T) {
	dir := t.TempDir()
	store := newRemoveStore(t, dir)
	calls := 0
	e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{
		"count": func(*workflow.Run) error { calls++; return nil },
	})
	start(t, e, "count", "run-1", nil)
	tick(t, e)

	paused, release := make(chan struct{}), make(chan struct{})
	store.afterLoad["run-1"] = func() { close(paused); <-release }
	listed := make(chan error, 1)
	go func() {
		_, err := e.List()
		listed <- err
	}()
	<-paused // List holds the old, completed run-1
	wantRemove(t, e, "run-1", nil)
	start(t, e, "count", "run-1", nil)
	close(release)
	if err := <-listed; err != nil {
		t.Fatal(err)
	}

	tick(t, e)
	if wantStatus(t, e, "run-1", workflow.StatusCompleted); calls != 2 {
		t.Errorf("the workflow ran %d times, want 2", calls)
	}
}

// Removing cancelled runs that never started a child reads each once and
// lists nothing, however many other runs the store holds.
func TestRemoveCancelledFlatRunsReadsOnlyThem(t *testing.T) {
	const cancelled, live = 20, 10
	store := newHookStore(t, t.TempDir())
	e := newStoreEngine(t, store, &clock{now: t0}, map[string]workflow.Func{"sleep": sleeper})
	for i := range live {
		start(t, e, "sleep", fmt.Sprintf("live-%d", i), nil)
	}
	for i := range cancelled {
		start(t, e, "sleep", fmt.Sprintf("done-%d", i), nil)
	}
	tick(t, e)
	for i := range cancelled {
		if err := e.Cancel(fmt.Sprintf("done-%d", i), "stop"); err != nil {
			t.Fatal(err)
		}
	}

	store.counts()
	store.listed()
	for i := range cancelled {
		wantRemove(t, e, fmt.Sprintf("done-%d", i), nil)
	}
	loads, _ := store.counts()
	total := 0
	for _, n := range loads {
		total += n
	}
	if lists := store.listed(); total != cancelled || lists != 0 {
		t.Errorf("removing %d cancelled runs made %d loads and %d lists, want %d and 0",
			cancelled, total, lists, cancelled)
	}
}

// savedFlag reads whether the file of the run id in dir notes a child.
func savedFlag(t *testing.T, dir, id string) bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		HasChildren bool `json:"has_children"`
	}
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	return saved.HasChildren
}

func TestRemoveAfterACrashAroundAChildsStart(t *testing.T) {
	flows := map[string]workflow.Func{"parent": parentOfKid, "kid": waitsForGo}

	t.Run("before the child's create", func(t *testing.T) {
		dir := t.TempDir()
		store := newHookStore(t, dir)
		e := newStoreEngine(t, store, &clock{now: t0}, flows)
		start(t, e, "parent", "parent", nil)
		store.onNextSave("kid", func() error {
			store.failNextSave("parent") // nothing after this lands
			return errors.New("the process died")
		})
		if _, err := e.Advance(context.Background(), "parent"); err == nil {
			t.Fatal("Advance that died: want an error")
		}
		if !savedFlag(t, dir, "parent") {
			t.Fatal("the parent's file does not note the child it was starting")
		}

		restarted := newEngine(t, dir, &clock{now: t0}, flows)
		if _, ok, err := restarted.Find("kid"); ok || err != nil {
			t.Fatalf("Find(kid) = %v, %v, want no child", ok, err)
		}
		if err := restarted.Cancel("parent", "stop"); err != nil {
			t.Fatal(err)
		}
		wantRemove(t, restarted, "parent", nil)
		wantGone(t, restarted, dir, "parent")
	})

	t.Run("after the child's create", func(t *testing.T) {
		dir := t.TempDir()
		store := newHookStore(t, dir)
		e := newStoreEngine(t, store, &clock{now: t0}, flows)
		start(t, e, "parent", "parent", nil)
		store.onNextSave("kid", func() error {
			store.failNextSave("parent") // the child lands, nothing after it
			return nil
		})
		if _, err := e.Advance(context.Background(), "parent"); err == nil {
			t.Fatal("Advance that died: want an error")
		}
		if !savedFlag(t, dir, "parent") {
			t.Fatal("the parent's file does not note its child")
		}

		restarted := newEngine(t, dir, &clock{now: t0}, flows)
		if err := restarted.Cancel("parent", "stop"); err != nil {
			t.Fatal(err)
		}
		wantStatus(t, restarted, "kid", workflow.StatusCancelled) // by the cascade, at once
		wantRefused(t, restarted, "parent")
		wantRemove(t, restarted, "kid", nil)
		wantRemove(t, restarted, "parent", nil)
	})
}
