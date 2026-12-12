package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/events/internal/event"
)

// zeroReader yields deterministic bytes so generated ids differ only by their
// timestamp, making ordering assertions stable.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

// incrClock returns a clock that advances 1ms per call, so each Append gets a
// distinct, monotonically increasing timestamp (and id).
func incrClock(start time.Time) func() time.Time {
	cur := start
	return func() time.Time {
		t := cur
		cur = cur.Add(time.Millisecond)
		return t
	}
}

func newTestStore(t *testing.T, perCap, globalCap int) *Store {
	t.Helper()
	s, err := New(t.TempDir(), Options{
		PerSourceCap: perCap,
		GlobalCap:    globalCap,
		Now:          incrClock(time.Date(2026, 6, 29, 9, 0, 0, 0, time.UTC)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s.rand = zeroReader{}
	return s
}

// mustAppend appends an event the store must create: one with no key, or a
// key its source does not hold.
func mustAppend(t *testing.T, s *Store, ev event.Event) event.Event {
	t.Helper()
	got, created, err := s.Append(ev)
	if err != nil {
		t.Fatalf("Append(%q): %v", ev.Title, err)
	}
	if !created {
		t.Fatalf("Append(%q) created = false, want a new event", ev.Title)
	}
	return got
}

// mustRepeat appends an event whose source and key the store already holds,
// and returns the held event it answers with.
func mustRepeat(t *testing.T, s *Store, ev event.Event) event.Event {
	t.Helper()
	got, created, err := s.Append(ev)
	if err != nil {
		t.Fatalf("Append(%q): %v", ev.Title, err)
	}
	if created {
		t.Fatalf("Append(%q) created = true, want the held event for key %q", ev.Title, ev.Key)
	}
	return got
}

func diskLineCount(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	n := 0
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if len(bytes.TrimSpace(line)) > 0 {
			n++
		}
	}
	return n
}

func TestPurgeWholeSource(t *testing.T) {
	s := newTestStore(t, 0, 0)
	for i := 0; i < 3; i++ {
		mustAppend(t, s, event.Event{Source: "junk", Title: "j"})
	}
	mustAppend(t, s, event.Event{Source: "keep", Title: "k"})

	n, err := s.Purge("junk", "")
	if err != nil {
		t.Fatalf("Purge: %v", err)
	}
	if n != 3 {
		t.Errorf("purged = %d, want 3", n)
	}
	if got := s.Query(Filter{Source: "junk"}); len(got) != 0 {
		t.Errorf("junk still has %d events", len(got))
	}
	if _, err := os.Stat(filepath.Join(s.dir, "junk.jsonl")); !os.IsNotExist(err) {
		t.Errorf("junk.jsonl should be removed, stat err = %v", err)
	}
	if got := s.Query(Filter{Source: "keep"}); len(got) != 1 {
		t.Errorf("keep has %d events, want 1", len(got))
	}
}

func TestPurgeBeforeCursor(t *testing.T) {
	s := newTestStore(t, 0, 0)
	var evs []event.Event
	for i := 0; i < 4; i++ {
		evs = append(evs, mustAppend(t, s, event.Event{Source: "a", Title: "t"}))
	}

	// Drop the two oldest; the cursor is inclusive.
	n, err := s.Purge("a", evs[1].ID)
	if err != nil {
		t.Fatalf("Purge: %v", err)
	}
	if n != 2 {
		t.Errorf("purged = %d, want 2", n)
	}
	got := s.Query(Filter{Source: "a"})
	if len(got) != 2 {
		t.Fatalf("kept %d events, want 2", len(got))
	}
	if got[0].ID != evs[3].ID || got[1].ID != evs[2].ID {
		t.Errorf("kept wrong events: %v", got)
	}
	// The file is compacted to exactly the kept events.
	if n := diskLineCount(t, filepath.Join(s.dir, "a.jsonl")); n != 2 {
		t.Errorf("disk lines = %d, want 2", n)
	}
}

func TestPurgeUnknownSourceIsNoop(t *testing.T) {
	s := newTestStore(t, 0, 0)
	n, err := s.Purge("nope", "")
	if err != nil {
		t.Fatalf("Purge: %v", err)
	}
	if n != 0 {
		t.Errorf("purged = %d, want 0", n)
	}
}

func TestAppendValidates(t *testing.T) {
	s := newTestStore(t, 0, 0)
	for name, ev := range map[string]event.Event{
		"missing source": {Title: "x"},
		"missing title":  {Source: "a"},
		"bad level":      {Source: "a", Title: "x", Level: "fatal"},
		"bad kind":       {Source: "a", Title: "x", Kind: "Demo"},
		"bad key":        {Source: "a", Title: "x", Key: "a/b"},
	} {
		if _, _, err := s.Append(ev); err == nil {
			t.Errorf("%s should fail", name)
		}
	}
	if got := s.Query(Filter{}); len(got) != 0 {
		t.Errorf("refused events were stored: %+v", got)
	}
}

// TestSameKeyIsOneEvent holds the dedupe contract: a second append with the
// same source and key returns the held event and writes nothing, and the same
// key under another source is a separate event.
func TestSameKeyIsOneEvent(t *testing.T) {
	s := newTestStore(t, 0, 0)
	first := mustAppend(
		t,
		s,
		event.Event{Source: "a", Title: "first", Kind: "demo.hello", Key: "k1"},
	)
	if first.Kind != "demo.hello" || first.Key != "k1" {
		t.Errorf("stored kind %q key %q, want demo.hello and k1", first.Kind, first.Key)
	}

	again := mustRepeat(t, s, event.Event{Source: "A", Title: "second", Key: "k1"})
	if again.ID != first.ID || again.Title != "first" {
		t.Errorf("repeat returned %+v, want the held event %+v", again, first)
	}
	if got := s.Query(Filter{Source: "a"}); len(got) != 1 {
		t.Errorf("source a holds %d events, want 1", len(got))
	}
	if n := diskLineCount(t, s.filePath("a")); n != 1 {
		t.Errorf("disk lines = %d, want 1", n)
	}

	other := mustAppend(t, s, event.Event{Source: "b", Title: "first", Key: "k1"})
	if other.ID == first.ID {
		t.Error("the same key under another source shares an id")
	}

	// Events with no key are never deduped, even with the same title.
	mustAppend(t, s, event.Event{Source: "a", Title: "first"})
	mustAppend(t, s, event.Event{Source: "a", Title: "first"})
	if got := s.Query(Filter{Source: "a"}); len(got) != 3 {
		t.Errorf("source a holds %d events, want 3", len(got))
	}
}

// TestSameKeyAfterReload proves the key map is built on load: a key appended
// before a restart is still held after it, also when the file still carries
// an older line with the same key that the cap trimmed from memory.
func TestSameKeyAfterReload(t *testing.T) {
	dir := t.TempDir()
	clock := incrClock(time.Date(2026, 6, 29, 9, 0, 0, 0, time.UTC))
	s1, err := New(dir, Options{PerSourceCap: 4, Now: clock})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s1.rand = zeroReader{}
	mustAppend(t, s1, event.Event{Source: "a", Title: "old", Key: "k1"})
	for i := 0; i < 4; i++ {
		mustAppend(t, s1, event.Event{Source: "a", Title: "e" + strconv.Itoa(i)})
	}
	held := mustAppend(t, s1, event.Event{Source: "a", Title: "new", Key: "k1"})
	if n := diskLineCount(t, s1.filePath("a")); n != 6 {
		t.Fatalf("disk lines = %d, want 6 (the trimmed line not yet compacted)", n)
	}

	s2, err := New(dir, Options{PerSourceCap: 4, Now: clock})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	s2.rand = zeroReader{}
	got := mustRepeat(t, s2, event.Event{Source: "a", Title: "again", Key: "k1"})
	if got.ID != held.ID || got.Title != "new" {
		t.Errorf("after reload the key names %+v, want %+v", got, held)
	}
	if n := diskLineCount(t, s2.filePath("a")); n != 6 {
		t.Errorf("disk lines = %d, want 6 (a repeat writes nothing)", n)
	}
}

// TestKeyFreeAfterTrim frees a key once the per-source cap drops its event.
func TestKeyFreeAfterTrim(t *testing.T) {
	s := newTestStore(t, 2, 0)
	gone := mustAppend(t, s, event.Event{Source: "a", Title: "old", Key: "k1"})
	mustAppend(t, s, event.Event{Source: "a", Title: "x"})
	mustRepeat(t, s, event.Event{Source: "a", Title: "still held", Key: "k1"})
	mustAppend(t, s, event.Event{Source: "a", Title: "y"}) // cap 2 drops "old"

	fresh := mustAppend(t, s, event.Event{Source: "a", Title: "new", Key: "k1"})
	if fresh.ID == gone.ID {
		t.Error("a trimmed key came back with the trimmed event's id")
	}
	if got := mustRepeat(t, s, event.Event{Source: "a", Title: "again", Key: "k1"}); got.ID != fresh.ID {
		t.Errorf("key names %q, want the new event %q", got.ID, fresh.ID)
	}
}

// TestKeyFreeAfterPurge frees a key once a purge drops its event, and keeps
// it held when the purge keeps the event.
func TestKeyFreeAfterPurge(t *testing.T) {
	s := newTestStore(t, 0, 0)
	mustAppend(t, s, event.Event{Source: "a", Title: "t", Key: "k1"})
	if _, err := s.Purge("a", ""); err != nil {
		t.Fatalf("Purge: %v", err)
	}
	mustAppend(t, s, event.Event{Source: "a", Title: "after whole purge", Key: "k1"})

	cut := mustAppend(t, s, event.Event{Source: "a", Title: "cursor"})
	kept := mustAppend(t, s, event.Event{Source: "a", Title: "kept", Key: "k2"})
	if _, err := s.Purge("a", cut.ID); err != nil {
		t.Fatalf("Purge before: %v", err)
	}
	mustAppend(t, s, event.Event{Source: "a", Title: "after purge before", Key: "k1"})
	if got := mustRepeat(t, s, event.Event{Source: "a", Title: "x", Key: "k2"}); got.ID != kept.ID {
		t.Errorf("k2 names %q, want the kept event %q", got.ID, kept.ID)
	}
}

// TestFailedWriteHoldsNoKey keeps a key free when its line never reached the
// file, so a retry stores the event instead of answering duplicate.
func TestFailedWriteHoldsNoKey(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	s := newTestStore(t, 0, 0)
	if err := os.Chmod(s.dir, 0o555); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(s.dir, 0o755) })
	if _, _, err := s.Append(event.Event{Source: "a", Title: "t", Key: "k1"}); err == nil {
		t.Fatal("Append into a read-only directory succeeded")
	}
	if err := os.Chmod(s.dir, 0o755); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	mustAppend(t, s, event.Event{Source: "a", Title: "retry", Key: "k1"})
	if got := s.Query(Filter{Source: "a"}); len(got) != 1 || got[0].Title != "retry" {
		t.Errorf("source a holds %+v, want only the retry", got)
	}
}

// syncFails is a source file whose Sync fails after the write went through.
type syncFails struct{ *os.File }

func (syncFails) Sync() error { return errors.New("sync failed") }

// openSyncFails opens path the way the store does, with a Sync that fails.
func openSyncFails(path string) (lineFile, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	return syncFails{f}, nil
}

// TestHalfFailedWriteStoresOneEvent appends with a sync that fails after the
// line was written, then retries with the same key: one event, before and
// after a restart. The failed append takes its line back; if that fails too,
// the event stays held, so the retry finds it.
func TestHalfFailedWriteStoresOneEvent(t *testing.T) {
	ev := event.Event{Source: "a", Title: "t", Kind: "demo.hello", Key: "k1"}
	t.Run("line taken back", func(t *testing.T) {
		dir := t.TempDir()
		clk := newClock()
		s := openStore(t, dir, clk, Options{})
		s.openLine = openSyncFails
		if _, _, err := s.Append(ev); err == nil || errors.Is(err, ErrInvalid) {
			t.Fatalf("Append with a failing sync = %v, want a store fault", err)
		}
		if n := diskLineCount(t, s.filePath("a")); n != 0 {
			t.Fatalf("disk lines = %d after the failed append, want 0", n)
		}
		s.openLine = openLineFile
		stored := mustAppend(t, s, ev)
		if got := openStore(t, dir, clk, Options{}).Query(Filter{Source: "a"}); len(got) != 1 ||
			got[0].ID != stored.ID {
			t.Errorf("after a restart source a holds %+v, want only %s", got, stored.ID)
		}
	})
	t.Run("line stays", func(t *testing.T) {
		dir := t.TempDir()
		clk := newClock()
		s := openStore(t, dir, clk, Options{})
		s.openLine = openSyncFails
		s.truncate = func(string, int64) error { return errors.New("truncate failed") }
		if _, _, err := s.Append(ev); err == nil {
			t.Fatal("Append with a failing sync and truncate succeeded")
		}
		s.openLine, s.truncate = openLineFile, os.Truncate
		held := mustRepeat(t, s, ev)
		reopened := openStore(t, dir, clk, Options{})
		if got := reopened.Query(Filter{Source: "a"}); len(got) != 1 || got[0].ID != held.ID {
			t.Errorf("after a restart source a holds %+v, want only %s", got, held.ID)
		}
	})
}

// TestLoadKeepsLaterOfOneKey holds one event per source and key after a load
// when the file carries two lines with that key, as an append that failed
// after its write could leave: the later line, in Query, Feed and the key map.
func TestLoadKeepsLaterOfOneKey(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 6, 29, 9, 0, 0, 0, time.UTC)
	line := func(title, key string, offset time.Duration) event.Event {
		return event.Event{
			ID: event.NewID(at.Add(offset), zeroReader{}), Time: at.Add(offset),
			Source: "a", Level: event.LevelInfo, Kind: "demo.hello", Key: key, Title: title,
		}
	}
	earlier, other, later := line("earlier", "k1", 0), line("other", "k2", time.Second),
		line("later", "k1", 2*time.Second)
	var raw []byte
	for _, ev := range []event.Event{earlier, other, later} {
		b, err := json.Marshal(ev)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		raw = append(append(raw, b...), '\n')
	}
	if err := os.MkdirAll(filepath.Join(dir, sourcesSubdir), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, sourcesSubdir, "a.jsonl"), raw, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	s, err := New(dir, Options{Now: func() time.Time { return at.Add(time.Minute) }})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got := s.Query(Filter{Source: "a"})
	if len(got) != 2 || got[0].ID != later.ID || got[1].ID != other.ID {
		t.Errorf("Query = %+v, want later and other", got)
	}
	evs, _, _ := s.Feed("", 0)
	if len(evs) != 2 || evs[0].ID != other.ID || evs[1].ID != later.ID {
		t.Errorf("Feed = %+v, want other and later", evs)
	}
	if held := mustRepeat(t, s, event.Event{Source: "a", Title: "again", Key: "k1"}); held.ID != later.ID {
		t.Errorf("key k1 names %s, want the later line %s", held.ID, later.ID)
	}
}

// TestQueryKindFilter matches kind exactly; events with no kind never match.
func TestQueryKindFilter(t *testing.T) {
	s := newTestStore(t, 0, 0)
	mustAppend(t, s, event.Event{Source: "a", Title: "hello", Kind: "demo.hello"})
	mustAppend(t, s, event.Event{Source: "b", Title: "done", Kind: "demo.done"})
	mustAppend(t, s, event.Event{Source: "a", Title: "plain"})

	if got := s.Query(Filter{Kind: "demo.hello"}); len(got) != 1 || got[0].Title != "hello" {
		t.Errorf("kind demo.hello: %+v", got)
	}
	if got := s.Query(Filter{Kind: "demo"}); len(got) != 0 {
		t.Errorf("kind is exact, a prefix matched %d events", len(got))
	}
	if got := s.Query(Filter{}); len(got) != 3 {
		t.Errorf("no kind filter: len = %d, want 3", len(got))
	}
}

func TestAppendStampsAndDefaults(t *testing.T) {
	s := newTestStore(t, 0, 0)
	got := mustAppend(t, s, event.Event{Source: "DepS", Title: "hi"})
	if got.ID == "" {
		t.Error("ID should be stamped")
	}
	if got.Time.IsZero() {
		t.Error("Time should be stamped")
	}
	if got.Level != event.LevelInfo {
		t.Errorf("default level = %q, want info", got.Level)
	}
	if got.Source != "deps" {
		t.Errorf("source should be sanitized: got %q", got.Source)
	}
}

func TestQueryNewestFirst(t *testing.T) {
	s := newTestStore(t, 0, 0)
	mustAppend(t, s, event.Event{Source: "a", Title: "first"})
	mustAppend(t, s, event.Event{Source: "a", Title: "second"})
	mustAppend(t, s, event.Event{Source: "a", Title: "third"})

	got := s.Query(Filter{})
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3", len(got))
	}
	if got[0].Title != "third" || got[2].Title != "first" {
		t.Errorf("not newest-first: %q … %q", got[0].Title, got[2].Title)
	}
}

func TestPerSourceCapEviction(t *testing.T) {
	s := newTestStore(t, 500, 1500)
	for i := 0; i < 600; i++ {
		mustAppend(t, s, event.Event{Source: "bulk", Title: "e" + strconv.Itoa(i)})
	}
	got := s.Query(Filter{Source: "bulk"})
	if len(got) != 500 {
		t.Fatalf("in-memory count = %d, want 500", len(got))
	}
	// Newest kept, oldest evicted.
	if got[0].Title != "e599" {
		t.Errorf("newest = %q, want e599", got[0].Title)
	}
	for _, ev := range got {
		if ev.Title == "e0" {
			t.Fatal("oldest event e0 should have been evicted")
		}
	}
}

func TestCompactionBoundsDisk(t *testing.T) {
	s := newTestStore(t, 5, 1500)
	for i := 0; i < 20; i++ {
		mustAppend(t, s, event.Event{Source: "c", Title: "e" + strconv.Itoa(i)})
	}
	perCap := 5
	threshold := int(float64(perCap) * compactFactor)
	lines := diskLineCount(t, s.filePath("c"))
	if lines > threshold {
		t.Errorf("on-disk lines = %d, want <= %d after compaction", lines, threshold)
	}
	if got := s.Query(Filter{Source: "c"}); len(got) != 5 {
		t.Errorf("in-memory count = %d, want 5", len(got))
	}
}

func TestGlobalCap(t *testing.T) {
	s := newTestStore(t, 100, 10)
	for _, src := range []string{"a", "b", "c"} {
		for i := 0; i < 8; i++ {
			mustAppend(t, s, event.Event{Source: src, Title: "x"})
		}
	}
	got := s.Query(Filter{}) // 24 events, capped to 10
	if len(got) != 10 {
		t.Fatalf("len = %d, want 10 (global cap)", len(got))
	}
	if got[0].ID <= got[len(got)-1].ID {
		t.Error("result should be newest-first across sources")
	}
}

func TestQueryFilters(t *testing.T) {
	s := newTestStore(t, 0, 0)
	mustAppend(t, s, event.Event{Source: "a", Title: "alpha", Level: "info"})
	e2 := mustAppend(
		t,
		s,
		event.Event{Source: "a", Title: "beta", Level: "warn", Message: "needle here"},
	)
	mustAppend(
		t,
		s,
		event.Event{
			Source: "b",
			Title:  "gamma",
			Level:  "error",
			Tags:   map[string]string{"repo": "needle-repo"},
		},
	)

	if got := s.Query(Filter{Source: "a"}); len(got) != 2 {
		t.Errorf("source filter: len = %d, want 2", len(got))
	}
	if got := s.Query(Filter{Level: "error"}); len(got) != 1 || got[0].Title != "gamma" {
		t.Errorf("level filter: %+v", got)
	}
	if got := s.Query(Filter{Q: "NEEDLE"}); len(got) != 2 {
		t.Errorf("q substring (message+tags, case-insensitive): len = %d, want 2", len(got))
	}
	after := s.Query(Filter{AfterID: e2.ID})
	if len(after) != 1 || after[0].Title != "gamma" {
		t.Errorf("after_id-exclusive: %+v", after)
	}
	since := s.Query(Filter{Since: e2.Time})
	if len(since) != 2 || since[0].Title != "gamma" || since[1].Title != "beta" {
		t.Errorf("since-inclusive time bound: %+v", since)
	}
	if got := s.Query(Filter{Limit: 1}); len(got) != 1 {
		t.Errorf("limit: len = %d, want 1", len(got))
	}
}

func TestQueryBeforeCursor(t *testing.T) {
	s := newTestStore(t, 0, 0)
	var evs []event.Event
	for i := 0; i < 5; i++ {
		evs = append(evs, mustAppend(t, s, event.Event{Source: "a", Title: "e" + strconv.Itoa(i)}))
	}

	// Before is exclusive: only events strictly older than the cursor, newest-first.
	got := s.Query(Filter{Before: evs[3].ID})
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3", len(got))
	}
	if got[0].ID != evs[2].ID || got[2].ID != evs[0].ID {
		t.Errorf("not newest-first below cursor: %+v", got)
	}

	// Limit pages the window: the newest page under the cursor.
	page := s.Query(Filter{Before: evs[4].ID, Limit: 2})
	if len(page) != 2 || page[0].ID != evs[3].ID || page[1].ID != evs[2].ID {
		t.Errorf("before+limit page: %+v", page)
	}

	// AfterID and Before combine to the open interval (after_id, before).
	mid := s.Query(Filter{AfterID: evs[0].ID, Before: evs[4].ID})
	if len(mid) != 3 || mid[0].ID != evs[3].ID || mid[2].ID != evs[1].ID {
		t.Errorf("after_id+before window: %+v", mid)
	}

	// A cursor at the oldest id yields nothing.
	if got := s.Query(Filter{Before: evs[0].ID}); len(got) != 0 {
		t.Errorf("cursor at oldest: len = %d, want 0", len(got))
	}
}

func TestLoadAfterRestart(t *testing.T) {
	dir := t.TempDir()
	clock := incrClock(time.Date(2026, 6, 29, 9, 0, 0, 0, time.UTC))
	s1, err := New(dir, Options{PerSourceCap: 5, GlobalCap: 1500, Now: clock})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s1.rand = zeroReader{}
	for i := 0; i < 10; i++ {
		mustAppend(t, s1, event.Event{Source: "x", Title: "ev" + strconv.Itoa(i)})
	}

	s2, err := New(dir, Options{PerSourceCap: 5, GlobalCap: 1500})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got := s2.Query(Filter{Source: "x"})
	if len(got) != 5 {
		t.Fatalf("reloaded count = %d, want 5 (capped)", len(got))
	}
	if got[0].Title != "ev9" {
		t.Errorf("newest reloaded = %q, want ev9", got[0].Title)
	}
	for _, ev := range got {
		if ev.Title == "ev0" {
			t.Fatal("evicted ev0 should not survive reload")
		}
	}
}

func TestLoadSkipsMalformedLine(t *testing.T) {
	dir := t.TempDir()
	sources := filepath.Join(dir, sourcesSubdir)
	if err := os.MkdirAll(sources, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	good := event.Event{
		ID:     "00000000000000000001-0000",
		Time:   time.Date(2026, 6, 29, 9, 0, 0, 0, time.UTC),
		Source: "test",
		Level:  "info",
		Title:  "good",
	}
	raw, _ := json.Marshal(good)
	content := "{ this is not json\n" + string(raw) + "\n"
	if err := os.WriteFile(filepath.Join(sources, "test.jsonl"), []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	s, err := New(dir, Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got := s.Query(Filter{Source: "test"})
	if len(got) != 1 || got[0].Title != "good" {
		t.Fatalf("malformed line not skipped cleanly: %+v", got)
	}
}

// TestOldLineLoads reads a line written before kind and key existed: it loads
// and lists as before, and a new event without them writes neither field.
func TestOldLineLoads(t *testing.T) {
	dir := t.TempDir()
	sources := filepath.Join(dir, sourcesSubdir)
	if err := os.MkdirAll(sources, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	old := `{"id":"00000000000000000001-0000","time":"2026-06-29T09:00:00Z",` +
		`"source":"deps","level":"warn","title":"3 advisories","tags":{"repo":"x"}}` + "\n"
	if err := os.WriteFile(filepath.Join(sources, "deps.jsonl"), []byte(old), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	s, err := New(dir, Options{Now: incrClock(time.Date(2026, 6, 29, 10, 0, 0, 0, time.UTC))})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got := s.Query(Filter{Source: "deps"})
	if len(got) != 1 || got[0].Title != "3 advisories" || got[0].Level != "warn" ||
		got[0].Kind != "" || got[0].Key != "" {
		t.Fatalf("old line loaded as %+v", got)
	}

	mustAppend(t, s, event.Event{Source: "deps", Title: "next scan"})
	raw, err := os.ReadFile(s.filePath("deps"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if bytes.Contains(raw, []byte(`"kind"`)) || bytes.Contains(raw, []byte(`"key"`)) {
		t.Errorf("an event without kind or key wrote them:\n%s", raw)
	}
}

func TestSources(t *testing.T) {
	s := newTestStore(t, 0, 0)
	mustAppend(t, s, event.Event{Source: "zeta", Title: "x"})
	mustAppend(t, s, event.Event{Source: "alpha", Title: "x"})
	mustAppend(t, s, event.Event{Source: "alpha", Title: "y"})

	got := s.Sources()
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if got[0].Source != "alpha" || got[0].Count != 2 {
		t.Errorf("sorted/count wrong: %+v", got[0])
	}
	if got[1].Source != "zeta" || got[1].Count != 1 {
		t.Errorf("second source wrong: %+v", got[1])
	}
}
