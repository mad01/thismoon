package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mad01/thismoon/buildinfo"
	"github.com/mad01/thismoon/services/events/internal/event"
	"github.com/mad01/thismoon/services/events/internal/store"
)

// testInfo is the build metadata the test server reports on /version.
var testInfo = buildinfo.Info{
	Version:   "test-sha",
	Commit:    "0123456789abcdef0123456789abcdef01234567",
	Tag:       "events/v0.0.0",
	BuildTime: "2026-08-13T09:00:00Z",
}

// testHandler builds the routes over an empty temp store with the default caps
// and clock; the page route under test never reads the store. The routes
// come without the guard, which needs a listener's address; guard_test.go
// covers the guard.
func testHandler(t *testing.T) http.Handler {
	t.Helper()
	st, err := store.New(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return New(st, testInfo).routes()
}

func TestParseWindow(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	const id = "01762776000000000000-ab12"
	tests := []struct {
		name, since, afterID string
		wantSince            time.Time
		wantAfter            string
		wantErr              []string // substrings the error must carry
	}{
		{name: "empty"},
		{name: "span", since: "24h", wantSince: now.Add(-24 * time.Hour)},
		{name: "days", since: "7d", wantSince: now.Add(-7 * 24 * time.Hour)},
		{
			name:      "rfc3339",
			since:     "2026-11-09T08:00:00Z",
			wantSince: time.Date(2026, 11, 9, 8, 0, 0, 0, time.UTC),
		},
		{name: "after_id", afterID: id, wantAfter: id},
		{
			name: "both", since: "1h", afterID: id,
			wantSince: now.Add(-time.Hour), wantAfter: id,
		},
		{name: "legacy since id", since: id, wantAfter: id},
		{name: "bad since", since: "yesterday", wantErr: []string{"since must be", "after_id"}},
		{name: "bad after_id", afterID: "24h", wantErr: []string{"after_id must be", "since=24h"}},
		{name: "id twice", since: id, afterID: id, wantErr: []string{"once, as after_id"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			since, after, err := parseWindow(tc.since, tc.afterID, now)
			if len(tc.wantErr) > 0 {
				if err == nil {
					t.Fatalf("parseWindow = %v, %q; want an error", since, after)
				}
				for _, w := range tc.wantErr {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("error %q does not mention %q", err, w)
					}
				}
				return
			}
			if err != nil || !since.Equal(tc.wantSince) || after != tc.wantAfter {
				t.Errorf("parseWindow = %v, %q, %v; want %v, %q",
					since, after, err, tc.wantSince, tc.wantAfter)
			}
		})
	}
}

// TestQueryRejectsBadWindow holds the API to a 400 for a since it cannot
// read, where it used to return an empty success.
func TestQueryRejectsBadWindow(t *testing.T) {
	for _, path := range []string{
		"/api/events?since=yesterday",
		"/api/events?after_id=24h",
	} {
		rec := httptest.NewRecorder()
		testHandler(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "must be") {
			t.Errorf("GET %s body = %s, want the must-be message", path, rec.Body)
		}
	}
}

// serve sends one request to h and returns the recorded response. A body
// goes with Content-Type: application/json, as every producer sends it.
func serve(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	h.ServeHTTP(rec, req)
	return rec
}

// TestEmitDuplicate holds POST /api/events to 201 {"id"} for a new event and
// 200 {"id","duplicate":true} for a repeat of its source and key.
func TestEmitDuplicate(t *testing.T) {
	h := testHandler(t)
	const body = `{"source":"demo","title":"hello","kind":"demo.hello","key":"k1"}`

	first := serve(t, h, http.MethodPost, "/api/events", body)
	if first.Code != http.StatusCreated {
		t.Fatalf("first POST = %d %s, want 201", first.Code, first.Body)
	}
	var created map[string]any
	if err := json.Unmarshal(first.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	id, _ := created["id"].(string)
	if len(created) != 1 || id == "" {
		t.Fatalf("201 body = %v, want only the id", created)
	}

	second := serve(t, h, http.MethodPost, "/api/events", body)
	if second.Code != http.StatusOK {
		t.Fatalf("repeat POST = %d %s, want 200", second.Code, second.Body)
	}
	var dup struct {
		ID        string `json:"id"`
		Duplicate bool   `json:"duplicate"`
	}
	if err := json.Unmarshal(second.Body.Bytes(), &dup); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if dup.ID != id || !dup.Duplicate {
		t.Errorf("200 body = %+v, want id %s with duplicate true", dup, id)
	}

	bad := serve(t, h, http.MethodPost, "/api/events", `{"source":"demo","title":"x","key":"a/b"}`)
	if bad.Code != http.StatusBadRequest || !strings.Contains(bad.Body.String(), "invalid key") {
		t.Errorf("bad key POST = %d %s, want 400 naming the key", bad.Code, bad.Body)
	}
}

// TestEmitBodyLimit stores a body of maxEmitBody bytes and refuses one byte
// more with 413, storing nothing. The stored body is all '<', which the store
// writes six bytes each, and a reload still reads its line.
func TestEmitBodyLimit(t *testing.T) {
	dir := t.TempDir()
	st, err := store.New(dir, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	h := New(st, testInfo).routes()
	// body returns an event of exactly size bytes, its message padded with '<'.
	body := func(source string, size int) string {
		const shell = `{"source":"%s","title":"big","message":"%s"}`
		pad := size - len(fmt.Sprintf(shell, source, ""))
		return fmt.Sprintf(shell, source, strings.Repeat("<", pad))
	}

	under := serve(t, h, http.MethodPost, "/api/events", body("under", maxEmitBody))
	if under.Code != http.StatusCreated {
		t.Errorf("POST of %d bytes = %d %s, want 201", maxEmitBody, under.Code, under.Body)
	}
	over := serve(t, h, http.MethodPost, "/api/events", body("over", maxEmitBody+1))
	if over.Code != http.StatusRequestEntityTooLarge ||
		!strings.Contains(over.Body.String(), "512 KiB") {
		t.Errorf(
			"POST of %d bytes = %d %s, want 413 naming the limit",
			maxEmitBody+1,
			over.Code,
			over.Body,
		)
	}
	if held := st.Query(store.Filter{Source: "over"}); len(held) != 0 {
		t.Errorf("source over holds %d events, want none", len(held))
	}

	reloaded, err := store.New(dir, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if held := reloaded.Query(store.Filter{Source: "under"}); len(held) != 1 {
		t.Errorf("after a reload source under holds %d events, want 1", len(held))
	}
}

// TestEmitStoreFaultIs500 answers 500 when the store cannot write a valid
// event, so a producer does not read the fault as a bad event, and still 400
// for an event the store refuses.
func TestEmitStoreFaultIs500(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	dir := t.TempDir()
	st, err := store.New(dir, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	h := New(st, testInfo).routes()
	sources := filepath.Join(dir, "sources")
	if err := os.Chmod(sources, 0o555); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(sources, 0o755) })

	if rec := serve(t, h, http.MethodPost, "/api/events", `{"source":"demo","title":"t"}`); rec.Code != http.StatusInternalServerError {
		t.Errorf("POST into a read-only store = %d %s, want 500", rec.Code, rec.Body)
	}
	if rec := serve(t, h, http.MethodPost, "/api/events", `{"source":"demo"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("POST with no title = %d %s, want 400", rec.Code, rec.Body)
	}
}

// TestEmitSameKeyConcurrent posts one source and key from many goroutines at
// once: exactly one post creates the event, every other one names it.
func TestEmitSameKeyConcurrent(t *testing.T) {
	h := testHandler(t)
	const posts = 32
	const body = `{"source":"demo","title":"race","kind":"demo.hello","key":"k1"}`
	start := make(chan struct{})
	type answer struct {
		code int
		id   string
	}
	answers := make(chan answer, posts)
	var wg sync.WaitGroup
	for range posts {
		wg.Go(func() {
			<-start
			rec := serve(t, h, http.MethodPost, "/api/events", body)
			var got emitResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &got)
			answers <- answer{code: rec.Code, id: got.ID}
		})
	}
	close(start)
	wg.Wait()
	close(answers)

	created, ids := 0, map[string]bool{}
	for a := range answers {
		switch a.code {
		case http.StatusCreated:
			created++
		case http.StatusOK:
		default:
			t.Errorf("POST = %d, want 201 or 200", a.code)
		}
		ids[a.id] = true
	}
	if created != 1 || len(ids) != 1 {
		t.Errorf("%d posts created, naming %d ids; want 1 and 1", created, len(ids))
	}
	var held []event.Event
	rec := serve(t, h, http.MethodGet, "/api/events?source=demo", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &held); err != nil || len(held) != 1 {
		t.Errorf("source demo holds %s, want one event", rec.Body)
	}
}

// TestQueryKindFilter holds GET /api/events?kind= to an exact match, still
// answered as a bare array.
func TestQueryKindFilter(t *testing.T) {
	h := testHandler(t)
	for _, body := range []string{
		`{"source":"demo","title":"hello","kind":"demo.hello"}`,
		`{"source":"demo","title":"done","kind":"demo.done"}`,
		`{"source":"demo","title":"plain"}`,
	} {
		if rec := serve(t, h, http.MethodPost, "/api/events", body); rec.Code != http.StatusCreated {
			t.Fatalf("POST %s = %d %s", body, rec.Code, rec.Body)
		}
	}
	for path, want := range map[string]int{
		"/api/events?kind=demo.hello": 1,
		"/api/events?kind=demo":       0,
		"/api/events":                 3,
	} {
		rec := serve(t, h, http.MethodGet, path, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body)
		}
		var evs []event.Event
		if err := json.Unmarshal(rec.Body.Bytes(), &evs); err != nil {
			t.Fatalf("GET %s is not a bare array: %v", path, err)
		}
		if len(evs) != want {
			t.Errorf("GET %s = %d events, want %d", path, len(evs), want)
		}
		if want == 1 && evs[0].Kind != "demo.hello" {
			t.Errorf("GET %s returned kind %q", path, evs[0].Kind)
		}
	}
}

// TestPageTailsWithAfterID keeps the timeline's live tail on the cursor
// parameter, so a since span never reads the newest id.
func TestPageTailsWithAfterID(t *testing.T) {
	if !strings.Contains(string(indexHTML), "fetchMerged('after_id', newestId)") {
		t.Error("timeline page no longer tails with after_id")
	}
}

// TestPageServesShell asserts the timeline page is the webkit-chromed static
// shell and links the themes page webkit serves, so a reader can pick a
// palette family from events too.
func TestPageServesShell(t *testing.T) {
	rec := httptest.NewRecorder()
	testHandler(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("GET / Content-Type = %q, want text/html", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<wk-header", "/webkit/webkit.js", `<a data-nav href="/webkit/themes">Themes</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("shell missing %q", want)
		}
	}
}
