package app

import (
	"context"
	"errors"
	"testing"

	"github.com/mad01/thismoon/kit/workflow"
)

// liveIDs returns the ids the hub holds.
func liveIDs(h *hub) map[string]workflow.Status {
	ids := map[string]workflow.Status{}
	h.scan(func(in workflow.Info) { ids[in.ID] = in.Status })
	return ids
}

// TestNotifyStoreFollowsTheEngine: every save reaches the hub, a finished
// run leaves it, and Engine.Remove deletes through the store.
func TestNotifyStoreFollowsTheEngine(t *testing.T) {
	files, err := workflow.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := newHub()
	eng := workflow.New(notifyStore{Store: files, hub: h}, workflow.Config{})
	if err := eng.Register("demo", func(r *workflow.Run) error {
		_, _, err := workflow.WaitFor[bool](r, "ack", 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	woke := h.subscribe()
	if _, err := eng.Start("demo", "demo.k1", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-woke:
	default:
		t.Fatal("a save did not wake the hub's waiters")
	}
	if got := liveIDs(h); got["demo.k1"] != workflow.StatusPending {
		t.Fatalf("hub after start = %v, want demo.k1 pending", got)
	}
	if _, err := eng.Advance(context.Background(), "demo.k1"); err != nil {
		t.Fatal(err)
	}
	if got := liveIDs(h); got["demo.k1"] != workflow.StatusWaiting {
		t.Fatalf("hub at the wait = %v, want demo.k1 waiting", got)
	}
	if err := eng.Resume("demo.k1", "ack", true); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Advance(context.Background(), "demo.k1"); err != nil {
		t.Fatal(err)
	}
	if got := liveIDs(h); len(got) != 0 {
		t.Fatalf("hub after the run completed = %v, want empty", got)
	}

	h.load([]workflow.Info{{ID: "demo.k1", Status: workflow.StatusRunning}}) // a stale entry
	if err := eng.Remove("demo.k1"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := files.Load("demo.k1"); !errors.Is(err, workflow.ErrNotFound) {
		t.Errorf("the run file after Remove: %v, want not found", err)
	}
	if got := liveIDs(h); len(got) != 0 {
		t.Errorf("hub after Remove = %v, want the stale entry gone", got)
	}
}
