package feed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/flows/internal/app/apptest"
)

func TestCursorFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cursor.json")
	if after, found, err := loadCursor(path); err != nil || found || after != "" {
		t.Fatalf("load with no file = %q, %v, %v; want not found", after, found, err)
	}
	stale := filepath.Join(filepath.Dir(path), ".cursor.json.123")
	if err := os.WriteFile(stale, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"", "00000000000000000042-00ff"} {
		if err := saveCursor(path, want); err != nil {
			t.Fatal(err)
		}
		after, found, err := loadCursor(path)
		if err != nil || !found || after != want {
			t.Errorf("load after saving %q = %q, %v, %v", want, after, found, err)
		}
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("the temp file a crash left is still there: %v", err)
	}
}

// TestUnreadableCursorIsAnError: a cursor file that says nothing usable
// stops New, so the caller never guesses where to start.
func TestUnreadableCursorIsAnError(t *testing.T) {
	for name, body := range map[string]string{
		"not json":   "{after",
		"no after":   `{}`,
		"not string": `{"after":5}`,
		"head":       `{"after":"head"}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cursor.json")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			r, err := New(Config{CursorPath: path})
			if err == nil || r != nil || !strings.Contains(err.Error(), "cursor") {
				t.Errorf(
					"New with cursor %s = %v, %v; want an error that names the cursor",
					body,
					r,
					err,
				)
			}
		})
	}
}

// TestCatchUpReadsEveryPage: CatchUp reads with no hold, page after page,
// until a page comes back short, and saves the cursor at the end.
func TestCatchUpReadsEveryPage(t *testing.T) {
	f := &fakeFeed{}
	for i := range 2*PageSize + 1 {
		f.ids = append(f.ids, fmt.Sprintf("%020d-0000", i+1))
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	path := filepath.Join(t.TempDir(), "cursor.json")
	if err := saveCursor(path, ""); err != nil {
		t.Fatal(err)
	}
	var got []string
	r := newReader(t, srv.URL, path, func(_ context.Context, p Page) error {
		for _, ev := range p.Events {
			got = append(got, ev.ID)
		}
		return nil
	}, nil)
	r.CatchUp(context.Background())

	if !slices.Equal(got, f.ids) {
		t.Errorf("handled %d events, want all %d in order", len(got), len(f.ids))
	}
	reads := f.queries()
	if len(reads) != 3 {
		t.Fatalf("reads = %d, want 3 (two full pages and a short one)", len(reads))
	}
	for _, q := range reads {
		if q.Get("wait") != "0s" || q.Get("limit") != strconv.Itoa(PageSize) {
			t.Errorf("read %v, want wait 0s and limit %d", q, PageSize)
		}
	}
	if after, _, _ := loadCursor(path); after != f.ids[len(f.ids)-1] {
		t.Errorf("saved cursor = %q, want the last id", after)
	}
	if st := r.State(); st.After != f.ids[len(f.ids)-1] || st.ReadAt.IsZero() || st.Error != "" {
		t.Errorf("state = %+v, want the last id, a read time and no error", st)
	}
}

// TestGapIsLoggedOnce: a gap the feed reports on several reads in a row
// is one log line, and the state keeps it.
func TestGapIsLoggedOnce(t *testing.T) {
	f := &fakeFeed{
		gap: true,
		ids: []string{"00000000000000000001-0000", "00000000000000000002-0000"},
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	path := filepath.Join(t.TempDir(), "cursor.json")
	if err := saveCursor(path, ""); err != nil {
		t.Fatal(err)
	}
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	pages := 0
	r := newReader(t, srv.URL, path, func(context.Context, Page) error {
		pages++
		if pages == 1 {
			return errors.New("a store fault")
		}
		return nil
	}, logf)
	r.CatchUp(context.Background()) // reads the gap, fails to handle the page
	r.CatchUp(context.Background()) // reads it again, handles it

	gapLines := 0
	for _, l := range logs {
		if strings.Contains(l, "gap") {
			gapLines++
		}
	}
	if gapLines != 1 {
		t.Errorf("gap log lines = %d, want 1:\n%s", gapLines, strings.Join(logs, "\n"))
	}
	if st := r.State(); !st.Gap || st.GapAt.IsZero() || st.Error != "" {
		t.Errorf("state = %+v, want the gap with its time, and no error", st)
	}
}

func newReader(
	t *testing.T, base, path string,
	handle func(context.Context, Page) error,
	logf func(string, ...any),
) *Reader {
	t.Helper()
	if logf == nil {
		logf = func(string, ...any) {}
	}
	r, err := New(Config{
		URL: base, CursorPath: path, Handle: handle, Report: func(State) {},
		Clock: apptest.NewClock(time.Now()), Logf: logf,
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// fakeFeed serves GET /api/feed over a fixed list of event ids, as the
// events service does, and records each read's query. A held read with
// nothing to return holds until the client leaves.
type fakeFeed struct {
	ids []string // oldest first
	gap bool

	mu    sync.Mutex
	reads []url.Values
}

func (f *fakeFeed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f.mu.Lock()
	f.reads = append(f.reads, q)
	f.mu.Unlock()
	after := q.Get("after")
	limit, _ := strconv.Atoi(q.Get("limit"))
	var page []map[string]string
	cursor := after
	if len(f.ids) > 0 {
		cursor = f.ids[len(f.ids)-1]
	}
	if after != head {
		for _, id := range f.ids {
			if id > after && len(page) < limit {
				page = append(page, map[string]string{"id": id, "kind": "demo.hello"})
			}
		}
		if len(page) == limit {
			cursor = page[limit-1]["id"]
		}
	}
	if len(page) == 0 && q.Get("wait") != "0s" {
		<-r.Context().Done()
		return
	}
	if page == nil {
		page = []map[string]string{}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"events": page, "cursor": cursor, "gap": f.gap})
}

// queries returns the queries of the reads so far.
func (f *fakeFeed) queries() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reads)
}
