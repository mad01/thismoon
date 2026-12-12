package workflow

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
)

// known reports whether the Engine holds a lock and a finished note of
// the run id.
func (e *Engine) known(id string) (locked, noted bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, locked = e.locks[id]
	_, noted = e.finished[id]
	return locked, noted
}

// Remove drops the run's lock and finished note, so pruning runs keeps
// the Engine's maps from growing; a Remove of an unknown id leaves no lock
// behind either.
func TestRemoveDropsTheLockAndNote(t *testing.T) {
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := New(store, Config{})
	if err := e.Register("noop", func(*Run) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Start("noop", "run-1", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if locked, noted := e.known("run-1"); !locked || !noted {
		t.Fatalf("before Remove: lock %v, note %v, want both", locked, noted)
	}
	if err := e.Remove("run-1"); err != nil {
		t.Fatal(err)
	}
	if locked, noted := e.known("run-1"); locked || noted {
		t.Errorf("after Remove: lock %v, note %v, want neither", locked, noted)
	}
	if err := e.Remove("never"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Remove of an unknown id = %v, want ErrNotFound", err)
	}
	if locked, _ := e.known("never"); locked {
		t.Error("Remove of an unknown id left a lock behind")
	}
}

// lockCount returns how many run locks the Engine holds.
func (e *Engine) lockCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.locks)
}

// vanishStore is a FileStore that deletes the run id right after the first
// Load that finds it, as a Remove between a Tick's scan and its advance
// would.
type vanishStore struct {
	*FileStore
	id   string
	once sync.Once
}

func (s *vanishStore) Load(id string) ([]byte, error) {
	data, err := s.FileStore.Load(id)
	if id == s.id && err == nil {
		s.once.Do(func() { _ = s.Delete(id) })
	}
	return data, err
}

// Calls on ids that hold no run leave no lock behind, so a caller that
// sends values to runs that never started does not grow the Engine.
func TestLockOfAMissingRunIsDropped(t *testing.T) {
	fs, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store := &vanishStore{FileStore: fs, id: "gone"}
	e := New(store, Config{})
	if err := e.Register("noop", func(*Run) error { return nil }); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i := range 2000 {
		id := fmt.Sprintf("never-%d", i)
		if _, err := e.Advance(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Advance(%s) = %v, want ErrNotFound", id, err)
		}
		if err := e.Resume(id, "go", 1); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Resume(%s) = %v, want ErrNotFound", id, err)
		}
		if err := e.Cancel(id, "stop"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Cancel(%s) = %v, want ErrNotFound", id, err)
		}
	}
	if _, err := e.Start("noop", "gone", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Tick(ctx); err != nil { // the scan reads gone, the advance finds none
		t.Fatal(err)
	}
	if n := e.lockCount(); n != 0 {
		t.Errorf("the Engine holds %d locks after calls on missing runs, want 0", n)
	}
}

// Calls on an id that holds no run yet race the Start that makes it: the
// run is made once and kept, and no two advances of it run at once, as
// two locks of one id would allow.
func TestLockOfAMissingRunRacesStart(t *testing.T) {
	const ids, workers, rounds = 20, 8, 5
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := New(store, Config{})
	var inside sync.Map // run id to *atomic.Int32: its steps under way
	var overlaps atomic.Int32
	err = e.Register("once", func(r *Run) error {
		return r.Do("work", func(context.Context) error {
			n, _ := inside.LoadOrStore(r.ID(), &atomic.Int32{})
			if n.(*atomic.Int32).Add(1) > 1 {
				overlaps.Add(1)
			}
			runtime.Gosched()
			n.(*atomic.Int32).Add(-1)
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for n := range ids {
		id := fmt.Sprintf("run-%d", n)
		var made atomic.Int32
		var wg sync.WaitGroup
		for w := range workers {
			wg.Go(func() {
				for range rounds {
					var err error
					switch w % 4 {
					case 0:
						var ok bool
						if ok, err = e.Start("once", id, nil); ok {
							made.Add(1)
						}
					case 1:
						_, err = e.Advance(ctx, id)
					case 2:
						err = e.Resume(id, "go", 1)
					case 3:
						err = e.Cancel(id, "stop")
					}
					if err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrFinished) {
						t.Errorf("%s: %v", id, err)
					}
				}
			})
		}
		wg.Wait()
		if _, ok, err := e.Find(id); made.Load() != 1 || !ok || err != nil {
			t.Fatalf("%s: made %d times, found %v, %v, want made once and found",
				id, made.Load(), ok, err)
		}
	}
	if overlaps.Load() != 0 {
		t.Errorf("%d steps ran while another advance of their run ran", overlaps.Load())
	}
}
