package eventstest

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestStartPostThenFeed posts an event with a kind through the returned URL
// and reads it back from the feed.
func TestStartPostThenFeed(t *testing.T) {
	base := Start(t)
	client := &http.Client{Timeout: 5 * time.Second}

	resp, err := client.Post(base+"/api/events", "application/json",
		strings.NewReader(`{"source":"demo","title":"hello","kind":"demo.hello","key":"k1"}`))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	var created struct {
		ID string `json:"id"`
	}
	err = json.NewDecoder(resp.Body).Decode(&created)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusCreated || created.ID == "" {
		t.Fatalf("POST = %d %+v %v, want 201 with an id", resp.StatusCode, created, err)
	}

	resp, err = client.Get(base + "/api/feed")
	if err != nil {
		t.Fatalf("GET feed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var feed struct {
		Events []struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
			Key  string `json:"key"`
		} `json:"events"`
		Cursor string `json:"cursor"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&feed); err != nil {
		t.Fatalf("decode feed: %v", err)
	}
	if len(feed.Events) != 1 || feed.Events[0].ID != created.ID ||
		feed.Events[0].Kind != "demo.hello" || feed.Events[0].Key != "k1" ||
		feed.Cursor != created.ID {
		t.Errorf("feed = %+v, want the posted event %s", feed, created.ID)
	}
}

// TestStartCleanupEndsHeldRead leaves a held feed read open at cleanup and
// expects the cleanup to finish well before the read's 30s wait.
func TestStartCleanupEndsHeldRead(t *testing.T) {
	var base string
	done := make(chan struct{})
	start := time.Now()
	t.Run("held", func(t *testing.T) {
		base = Start(t)
		go func() {
			defer close(done)
			client := &http.Client{Timeout: 10 * time.Second}
			resp, err := client.Get(base + "/api/feed?wait=30s")
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
		time.Sleep(10 * time.Millisecond)
	})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the held read outlived the cleanup")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("cleanup took %s, want it to end the held read at once", took)
	}
}
