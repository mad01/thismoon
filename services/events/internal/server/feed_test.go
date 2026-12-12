package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/events/internal/event"
	"github.com/mad01/thismoon/services/events/internal/store"
)

// waitLimit bounds every wait in these tests, so a hang fails the test
// instead of the run.
const waitLimit = 5 * time.Second

// holdingServer returns a Server over an empty store, and a channel that
// receives each time one of its held reads starts to wait, so a test acts
// only once the read waits.
func holdingServer(t *testing.T) (*Server, <-chan struct{}) {
	t.Helper()
	st, err := store.New(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv := New(st, testInfo)
	waiting := make(chan struct{}, 16)
	srv.holding = func() {
		select {
		case waiting <- struct{}{}:
		default:
		}
	}
	return srv, waiting
}

// awaitHold returns once a held read has started to wait.
func awaitHold(t *testing.T, waiting <-chan struct{}) {
	t.Helper()
	select {
	case <-waiting:
	case <-time.After(waitLimit):
		t.Fatal("the read never started to wait")
	}
}

// awaitFeed returns the answer of a held read.
func awaitFeed(t *testing.T, got <-chan feedBody) feedBody {
	t.Helper()
	select {
	case body := <-got:
		return body
	case <-time.After(waitLimit):
		t.Fatal("the held read never answered")
		return feedBody{}
	}
}

// feedBody is the decoded answer of GET /api/feed.
type feedBody struct {
	Events []event.Event `json:"events"`
	Cursor string        `json:"cursor"`
	Gap    bool          `json:"gap"`
}

// post emits one event through h and fails the test unless it is stored.
func post(t *testing.T, h http.Handler, body string) string {
	t.Helper()
	rec := serve(t, h, http.MethodPost, "/api/events", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST %s = %d %s", body, rec.Code, rec.Body)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return created.ID
}

// getFeed reads url, a feed URL on a live server, and decodes the answer.
func getFeed(t *testing.T, url string) feedBody {
	t.Helper()
	client := &http.Client{Timeout: waitLimit}
	resp, err := client.Get(url)
	if err != nil {
		t.Errorf("GET %s: %v", url, err)
		return feedBody{}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET %s = %d", url, resp.StatusCode)
	}
	var body feedBody
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Errorf("decode: %v", err)
	}
	return body
}

// TestFeedResponseShape holds GET /api/feed to an object with events (never
// null), cursor and gap, carrying only events with a kind.
func TestFeedResponseShape(t *testing.T) {
	h := testHandler(t)
	rec := serve(t, h, http.MethodGet, "/api/feed", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/feed = %d %s", rec.Code, rec.Body)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"events":[],"cursor":"","gap":false}` {
		t.Errorf("empty store body = %s", got)
	}

	hello := post(t, h, `{"source":"demo","title":"hello","kind":"demo.hello"}`)
	plain := post(t, h, `{"source":"demo","title":"plain"}`)
	rec = serve(t, h, http.MethodGet, "/api/feed", "")
	var body feedBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Events) != 1 || body.Events[0].ID != hello || body.Cursor != plain || body.Gap {
		t.Errorf("feed = %+v, want the kind event and the newest id %s", body, plain)
	}

	rec = serve(t, h, http.MethodGet, "/api/feed?after=head", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Events) != 0 || body.Cursor != plain {
		t.Errorf("head = %+v, want no events and cursor %s", body, plain)
	}
}

// TestFeedRejectsBadParams answers 400 naming the parameter for a limit,
// wait or after it cannot read.
func TestFeedRejectsBadParams(t *testing.T) {
	h := testHandler(t)
	for query, param := range map[string]string{
		"limit=0":         "limit",
		"limit=1001":      "limit",
		"limit=ten":       "limit",
		"wait=61s":        "wait",
		"wait=-1s":        "wait",
		"wait=soon":       "wait",
		"after=yesterday": "after",
	} {
		rec := serve(t, h, http.MethodGet, "/api/feed?"+query, "")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET ?%s = %d, want 400", query, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), param+" must be") {
			t.Errorf("GET ?%s body = %s, want it to name %s", query, rec.Body, param)
		}
	}
	for _, query := range []string{"limit=1", "limit=1000", "wait=0s", "after=head"} {
		if rec := serve(t, h, http.MethodGet, "/api/feed?"+query, ""); rec.Code != http.StatusOK {
			t.Errorf("GET ?%s = %d %s, want 200", query, rec.Code, rec.Body)
		}
	}
}

// TestFeedHeldReadWakesOnAppend holds a read for up to 60s, appends a kind
// event only once the read waits, and needs the answer well inside the
// limit: only the wake ends the read that early.
func TestFeedHeldReadWakesOnAppend(t *testing.T) {
	srv, waiting := holdingServer(t)
	h := srv.Handler()
	live := httptest.NewServer(h)
	t.Cleanup(live.Close)
	cursor := post(t, h, `{"source":"demo","title":"plain"}`)

	got := make(chan feedBody, 1)
	go func() { got <- getFeed(t, live.URL+"/api/feed?wait=60s&after="+cursor) }()
	awaitHold(t, waiting)
	id := post(t, h, `{"source":"demo","title":"hello","kind":"demo.hello"}`)

	body := awaitFeed(t, got)
	if len(body.Events) != 1 || body.Events[0].ID != id || body.Cursor != id {
		t.Errorf("held read = %+v, want the appended event %s", body, id)
	}
	if again := len(waiting); again != 0 {
		t.Errorf("the read waited %d more times, want it to end at the wake", again)
	}
}

// TestFeedHeldReadSleepsThroughPlainEvents appends plain events while a read
// waits: none wakes it, and at its time limit it answers no events and the
// newest id as its cursor.
func TestFeedHeldReadSleepsThroughPlainEvents(t *testing.T) {
	srv, waiting := holdingServer(t)
	h := srv.Handler()
	live := httptest.NewServer(h)
	t.Cleanup(live.Close)
	cursor := post(t, h, `{"source":"demo","title":"plain"}`)

	got := make(chan feedBody, 1)
	go func() { got <- getFeed(t, live.URL+"/api/feed?wait=200ms&after="+cursor) }()
	awaitHold(t, waiting)
	var newest string
	for range 3 {
		newest = post(t, h, `{"source":"demo","title":"plain"}`)
	}

	body := awaitFeed(t, got)
	if body.Events == nil || len(body.Events) != 0 || body.Cursor != newest {
		t.Errorf("held read = %+v, want [] and the newest id %s", body, newest)
	}
	if woken := len(waiting); woken != 0 {
		t.Errorf("plain appends woke the read %d times, want none", woken)
	}
}

// TestFeedHeldReadTimesOut answers an empty page with a fresh cursor once
// the wait ends with nothing appended.
func TestFeedHeldReadTimesOut(t *testing.T) {
	h := testHandler(t)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	cursor := post(t, h, `{"source":"demo","title":"plain"}`)

	start := time.Now()
	body := getFeed(t, srv.URL+"/api/feed?wait=50ms&after="+cursor)
	if waited := time.Since(start); waited < 50*time.Millisecond {
		t.Errorf("read returned after %s, want it held for the 50ms wait", waited)
	}
	if body.Events == nil || len(body.Events) != 0 || body.Cursor != cursor {
		t.Errorf("timed-out read = %+v, want [] and cursor %s", body, cursor)
	}
}

// TestFeedHeldReadEndsWithBaseContext ends a held read when the server's
// base context ends, as serve's does at shutdown.
func TestFeedHeldReadEndsWithBaseContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv, waiting := holdingServer(t)
	live := httptest.NewUnstartedServer(srv.Handler())
	live.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	live.Start()
	t.Cleanup(live.Close)

	got := make(chan feedBody, 1)
	go func() { got <- getFeed(t, live.URL+"/api/feed?wait=60s") }()
	awaitHold(t, waiting)
	cancel()

	if body := awaitFeed(t, got); body.Events == nil || len(body.Events) != 0 {
		t.Errorf("read ended by the base context = %+v, want an empty page", body)
	}
}
