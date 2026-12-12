package app

import (
	"encoding/json"
	"log"
	"sync"

	"github.com/mad01/thismoon/kit/workflow"
)

// hub holds the latest Info of every unfinished run, kept current by the
// saves the notifying stores publish, and wakes every waiter on each save.
//
// A wake is a channel that the next publish closes; a waiter takes it
// before it reads the hub, so a save after that read still wakes it, and
// a publish never blocks on a slow waiter. A finished run leaves the hub,
// since it never changes again: the hub's size follows the work in
// flight, not the history.
type hub struct {
	mu      sync.Mutex
	live    map[string]workflow.Info // unfinished runs by id
	changed chan struct{}            // closed and replaced by each publish
}

func newHub() *hub {
	return &hub{live: map[string]workflow.Info{}, changed: make(chan struct{})}
}

// publish records the saved Info in and wakes every waiter.
func (h *hub) publish(in workflow.Info) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.put(in)
	close(h.changed)
	h.changed = make(chan struct{})
}

// load records the Info of runs read at start, waking no one.
func (h *hub) load(runs []workflow.Info) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, in := range runs {
		h.put(in)
	}
}

// put records in. The caller holds h.mu.
func (h *hub) put(in workflow.Info) {
	if in.Status.Finished() {
		delete(h.live, in.ID)
		return
	}
	h.live[in.ID] = in
}

// forget drops the run id, waking no one.
func (h *hub) forget(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.live, id)
}

// subscribe returns a channel the next publish closes.
func (h *hub) subscribe() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.changed
}

// scan calls fn with every unfinished run, under the hub's lock, so fn
// must be quick and must not call back into the hub.
func (h *hub) scan(fn func(workflow.Info)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, in := range h.live {
		fn(in)
	}
}

// notifyStore is a workflow.Store that publishes each run it saves to a
// hub. Every other Store method passes through to the wrapped store.
type notifyStore struct {
	workflow.Store
	hub *hub
}

// Save saves the run, then publishes its Info. The saved document is the
// run's record, whose Info fields sit at its top level, so it decodes into
// a workflow.Info the way Engine.Find reads one.
func (s notifyStore) Save(id string, data []byte) error {
	if err := s.Store.Save(id, data); err != nil {
		return err
	}
	var in workflow.Info
	if err := json.Unmarshal(data, &in); err != nil {
		// The save landed, so it is no store fault: the run goes on, and
		// the hub shows it from its next save.
		log.Printf("flows: run %s saved, but its info does not decode: %v", id, err)
		return nil
	}
	s.hub.publish(in)
	return nil
}

// Delete deletes the run, then drops it from the hub. Engine.Remove
// deletes finished runs only, which the hub no longer holds, so this only
// clears an entry left by a final save that landed but reported an error.
// It wakes no waiter: a deleted run answers no wait.
func (s notifyStore) Delete(id string) error {
	if err := s.Store.Delete(id); err != nil {
		return err
	}
	s.hub.forget(id)
	return nil
}
