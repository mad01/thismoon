package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/events/internal/event"
)

// fakeClock is a clock a test sets by hand, so keep-by-age runs without
// sleeping. The store reads it under its own lock and the tests that use it
// run on one goroutine.
type fakeClock struct{ at time.Time }

func (c *fakeClock) Now() time.Time          { return c.at }
func (c *fakeClock) Advance(d time.Duration) { c.at = c.at.Add(d) }

func newClock() *fakeClock {
	return &fakeClock{at: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
}

// openStore opens the store in dir with opts and the clock clk.
func openStore(t *testing.T, dir string, clk *fakeClock, opts Options) *Store {
	t.Helper()
	opts.Now = clk.Now
	s, err := New(dir, opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

// titles lists the titles s holds for src, oldest first.
func titles(s *Store, src string) []string {
	var out []string
	evs := s.Query(Filter{Source: src})
	for i := len(evs) - 1; i >= 0; i-- {
		out = append(out, evs[i].Title)
	}
	return out
}

func kindEvent(title string) event.Event {
	return event.Event{Source: "a", Title: title, Kind: "demo.hello"}
}

func plainEvent(title string) event.Event {
	return event.Event{Source: "a", Title: title}
}

// TestKindEventKeptByAge holds an event with a kind past PerSourceCap until
// it is older than KindKeep, while a plain event goes at the cap as before,
// and an old kind event still among the newest PerSourceCap stays.
func TestKindEventKeptByAge(t *testing.T) {
	clk := newClock()
	s := openStore(t, t.TempDir(), clk, Options{PerSourceCap: 2, KindKeep: time.Hour, KindCap: 100})

	mustAppend(t, s, kindEvent("k0"))
	for _, title := range []string{"p1", "p2", "p3"} {
		mustAppend(t, s, plainEvent(title))
	}
	if got, want := titles(s, "a"), []string{"k0", "p2", "p3"}; !slices.Equal(got, want) {
		t.Fatalf("within the keep window: held %v, want %v", got, want)
	}

	clk.Advance(time.Hour) // k0 is exactly KindKeep old: still kept
	mustAppend(t, s, plainEvent("p4"))
	if got, want := titles(s, "a"), []string{"k0", "p3", "p4"}; !slices.Equal(got, want) {
		t.Fatalf("at the window's edge: held %v, want %v", got, want)
	}

	clk.Advance(time.Nanosecond)
	mustAppend(t, s, plainEvent("p5"))
	if got, want := titles(s, "a"), []string{"p4", "p5"}; !slices.Equal(got, want) {
		t.Fatalf("past the keep window: held %v, want %v", got, want)
	}

	mustAppend(t, s, kindEvent("k6"))
	clk.Advance(2 * time.Hour)
	mustAppend(t, s, plainEvent("p7"))
	if got, want := titles(s, "a"), []string{"k6", "p7"}; !slices.Equal(got, want) {
		t.Fatalf("an old kind event among the newest: held %v, want %v", got, want)
	}
}

// TestKindCapHolds keeps no more than KindCap events with a kind per source,
// the newest of them, counting those among the newest PerSourceCap too.
func TestKindCapHolds(t *testing.T) {
	clk := newClock()
	s := openStore(t, t.TempDir(), clk, Options{PerSourceCap: 1, KindKeep: time.Hour, KindCap: 3})

	for _, title := range []string{"k0", "k1", "k2", "k3", "k4"} {
		mustAppend(t, s, kindEvent(title))
	}
	if got, want := titles(s, "a"), []string{"k2", "k3", "k4"}; !slices.Equal(got, want) {
		t.Fatalf("held %v, want the newest 3 kind events %v", got, want)
	}

	mustAppend(t, s, plainEvent("p5"))
	if got, want := titles(s, "a"), []string{"k2", "k3", "k4", "p5"}; !slices.Equal(got, want) {
		t.Fatalf("a plain event at the head: held %v, want %v", got, want)
	}

	mustAppend(t, s, kindEvent("k6"))
	if got, want := titles(s, "a"), []string{"k3", "k4", "k6"}; !slices.Equal(got, want) {
		t.Fatalf("held %v, want %v (k6 at the head counts against the cap)", got, want)
	}
}

// TestTrimSameAfterReload reopens the store and finds the same events, also
// when the file still carries lines trim cut from memory, and the same feed.
func TestTrimSameAfterReload(t *testing.T) {
	dir := t.TempDir()
	clk := newClock()
	opts := Options{PerSourceCap: 2, KindKeep: time.Hour, KindCap: 3}
	s1 := openStore(t, dir, clk, opts)
	for i, title := range []string{"k0", "p1", "k2", "p3", "k4", "k5", "p6", "k7"} {
		if title[0] == 'k' {
			mustAppend(t, s1, kindEvent(title))
		} else {
			mustAppend(t, s1, plainEvent(title))
		}
		if i == 3 {
			clk.Advance(2 * time.Hour) // k0 and k2 age out of the window
		}
	}
	held := titles(s1, "a")
	if want := []string{"k4", "k5", "p6", "k7"}; !slices.Equal(held, want) {
		t.Fatalf("held %v, want %v", held, want)
	}
	if lines := diskLineCount(t, s1.filePath("a")); lines <= len(held) {
		t.Fatalf(
			"disk lines = %d, want more than the %d held: the reload must trim",
			lines,
			len(held),
		)
	}

	s2 := openStore(t, dir, clk, opts)
	if got := titles(s2, "a"); !slices.Equal(got, held) {
		t.Errorf("after reload held %v, want %v", got, held)
	}
	evs1, cursor1, _ := s1.Feed("", 0)
	evs2, cursor2, _ := s2.Feed("", 0)
	if !slices.EqualFunc(evs1, evs2, func(a, b event.Event) bool { return a.ID == b.ID }) ||
		cursor1 != cursor2 {
		t.Errorf("feed after reload = %v %q, want %v %q", evs2, cursor2, evs1, cursor1)
	}
}

// TestCompactionFollowsHeldEvents rewrites the file at compactFactor times
// the events memory holds, not at every append once the kind events held
// outnumber PerSourceCap.
func TestCompactionFollowsHeldEvents(t *testing.T) {
	clk := newClock()
	s := openStore(t, t.TempDir(), clk, Options{PerSourceCap: 2, KindKeep: time.Hour, KindCap: 100})
	for i := range 10 {
		mustAppend(t, s, kindEvent("k"+string(rune('a'+i))))
	}
	for _, title := range []string{"p1", "p2", "p3"} {
		mustAppend(t, s, plainEvent(title))
	}
	// Memory holds the 10 kind events and p2, p3; the file still has p1.
	if lines := diskLineCount(t, s.filePath("a")); lines != 13 {
		t.Fatalf("disk lines = %d, want 13: no rewrite below 1.5 times the 12 held", lines)
	}
	for range 10 {
		mustAppend(t, s, plainEvent("p"))
	}
	if lines := diskLineCount(t, s.filePath("a")); lines > 18 {
		t.Errorf("disk lines = %d, want at most 18 (1.5 times the 12 held)", lines)
	}
}

// TestIDsRiseWhenClockStepsBack stamps each new event above the newest id,
// also when the clock steps back or stands still, and after a reload, so a
// reader's cursor never passes a new event.
func TestIDsRiseWhenClockStepsBack(t *testing.T) {
	dir := t.TempDir()
	clk := newClock()
	s := openStore(t, dir, clk, Options{})

	first := mustAppend(t, s, kindEvent("first"))
	clk.Advance(-time.Hour)
	behind := mustAppend(t, s, kindEvent("behind"))
	same := mustAppend(t, s, kindEvent("same instant"))
	if behind.ID <= first.ID || same.ID <= behind.ID {
		t.Fatalf("ids do not rise: %s, %s, %s", first.ID, behind.ID, same.ID)
	}
	if !behind.Time.After(first.Time) {
		t.Errorf("stamp %v is not after %v", behind.Time, first.Time)
	}
	evs, _, _ := s.Feed(first.ID, 0)
	if len(evs) != 2 || evs[0].ID != behind.ID || evs[1].ID != same.ID {
		t.Errorf("Feed after the earlier id = %v, want the two new events", evs)
	}

	reopened := openStore(t, dir, clk, Options{})
	next := mustAppend(t, reopened, kindEvent("after reload"))
	if next.ID <= same.ID {
		t.Errorf("after reload id %s is not above %s", next.ID, same.ID)
	}
}

// TestFeedOrderAcrossSources returns only events with a kind, oldest first,
// merged across sources.
func TestFeedOrderAcrossSources(t *testing.T) {
	s := openStore(t, t.TempDir(), newClock(), Options{})
	var want []string
	for _, ev := range []event.Event{
		{Source: "a", Title: "a1", Kind: "demo.hello"},
		{Source: "b", Title: "b1", Kind: "demo.done"},
		{Source: "a", Title: "plain"},
		{Source: "b", Title: "b2", Kind: "demo.hello"},
		{Source: "a", Title: "a2", Kind: "demo.done"},
	} {
		got := mustAppend(t, s, ev)
		if ev.Kind != "" {
			want = append(want, got.ID)
		}
	}
	evs, _, _ := s.Feed("", 0)
	var got []string
	for _, ev := range evs {
		got = append(got, ev.ID)
	}
	if !slices.Equal(got, want) {
		t.Errorf("feed ids %v, want %v", got, want)
	}
}

// TestFeedPagesAndCursor pages with limit: a full page's cursor is its last
// id, the last page's cursor is the newest id, and that cursor keeps moving
// on a stream with no new kind events.
func TestFeedPagesAndCursor(t *testing.T) {
	s := openStore(t, t.TempDir(), newClock(), Options{})
	var ids []string
	for _, title := range []string{"k0", "k1", "k2", "k3", "k4"} {
		ids = append(ids, mustAppend(t, s, kindEvent(title)).ID)
	}
	last := mustAppend(t, s, plainEvent("plain"))

	page, cursor, _ := s.Feed("", 2)
	if len(page) != 2 || page[1].ID != ids[1] || cursor != ids[1] {
		t.Fatalf("page 1 = %v cursor %q, want k0, k1 and cursor %s", page, cursor, ids[1])
	}
	page, cursor, _ = s.Feed(cursor, 2)
	if len(page) != 2 || page[0].ID != ids[2] || cursor != ids[3] {
		t.Fatalf("page 2 = %v cursor %q, want k2, k3 and cursor %s", page, cursor, ids[3])
	}
	page, cursor, _ = s.Feed(cursor, 2)
	if len(page) != 1 || page[0].ID != ids[4] || cursor != last.ID {
		t.Fatalf("page 3 = %v cursor %q, want k4 and the newest id %s", page, cursor, last.ID)
	}

	quiet := mustAppend(t, s, plainEvent("quiet"))
	page, cursor, _ = s.Feed(cursor, 2)
	if len(page) != 0 || cursor != quiet.ID {
		t.Errorf(
			"quiet stream = %v cursor %q, want no events and cursor %s",
			page,
			cursor,
			quiet.ID,
		)
	}
}

// TestFeedGlobalCapPages cuts a page at GlobalCap and still hands out the
// page's last id, so a limit above the cap loses nothing.
func TestFeedGlobalCapPages(t *testing.T) {
	s := openStore(t, t.TempDir(), newClock(), Options{GlobalCap: 2})
	var want []string
	for _, title := range []string{"k0", "k1", "k2", "k3", "k4"} {
		want = append(want, mustAppend(t, s, kindEvent(title)).ID)
	}
	var got []string
	cursor := ""
	for range 5 {
		page, next, _ := s.Feed(cursor, 100)
		if len(page) > 2 {
			t.Fatalf("page of %d events, want at most the global cap 2", len(page))
		}
		for _, ev := range page {
			got = append(got, ev.ID)
		}
		cursor = next
	}
	if !slices.Equal(got, want) {
		t.Errorf("paged ids %v, want %v", got, want)
	}
}

// TestFeedHead returns no events and the newest id, on an empty store too.
func TestFeedHead(t *testing.T) {
	s := openStore(t, t.TempDir(), newClock(), Options{})
	evs, cursor, gap := s.Feed(FeedHead, 0)
	if len(evs) != 0 || cursor != "" || gap {
		t.Errorf("head of an empty store = %v %q %v, want nothing", evs, cursor, gap)
	}
	const foreign = "01761393600000000000-ab12"
	if evs, cursor, _ := s.Feed(foreign, 0); len(evs) != 0 || cursor != foreign {
		t.Errorf("an empty store = %v cursor %q, want after back", evs, cursor)
	}

	mustAppend(t, s, kindEvent("k0"))
	newest := mustAppend(t, s, plainEvent("p1"))
	evs, cursor, _ = s.Feed(FeedHead, 0)
	if len(evs) != 0 || cursor != newest.ID {
		t.Errorf("head = %v %q, want no events and %s", evs, cursor, newest.ID)
	}
}

// TestFeedGap reports a gap when trim dropped an unread event with a kind,
// by age or by the cap, and none for a reader that keeps up.
func TestFeedGap(t *testing.T) {
	t.Run("window passed", func(t *testing.T) {
		clk := newClock()
		s := openStore(t, t.TempDir(), clk, Options{PerSourceCap: 1, KindKeep: time.Hour})
		start := mustAppend(t, s, plainEvent("p0")).ID
		k1 := mustAppend(t, s, kindEvent("k1"))
		clk.Advance(2 * time.Hour)
		mustAppend(t, s, plainEvent("p2")) // k1 leaves by age
		if _, _, gap := s.Feed(start, 0); !gap {
			t.Error("a reader before k1 got no gap")
		}
		if _, _, gap := s.Feed(k1.ID, 0); gap {
			t.Error("a reader that read k1 got a gap")
		}
	})
	t.Run("cap dropped an unread event", func(t *testing.T) {
		s := openStore(t, t.TempDir(), newClock(), Options{PerSourceCap: 1, KindCap: 2})
		start := mustAppend(t, s, plainEvent("p0")).ID
		for _, title := range []string{"k1", "k2", "k3"} {
			mustAppend(t, s, kindEvent(title))
		}
		evs, _, gap := s.Feed(start, 0)
		if !gap || len(evs) != 2 || evs[0].Title != "k2" {
			t.Errorf("feed = %v gap %v, want k2, k3 and a gap for the dropped k1", evs, gap)
		}
	})
	t.Run("reader keeps up", func(t *testing.T) {
		clk := newClock()
		s := openStore(
			t,
			t.TempDir(),
			clk,
			Options{PerSourceCap: 1, KindKeep: time.Hour, KindCap: 2},
		)
		_, cursor, _ := s.Feed(FeedHead, 0)
		for i := range 10 {
			mustAppend(t, s, kindEvent("k"))
			mustAppend(t, s, plainEvent("p"))
			clk.Advance(time.Duration(i) * 20 * time.Minute)
			evs, next, gap := s.Feed(cursor, 0)
			if gap || len(evs) != 1 {
				t.Fatalf("round %d: feed = %v gap %v, want one event and no gap", i, evs, gap)
			}
			cursor = next
		}
	})
}

// TestFeedNoGapAfterQuietRestart reads on after a quiet week and a restart.
// Nothing was dropped, so a reader at the head gets no gap three times over
// and keeps its cursor, and a new reader that starts at head gets none either.
func TestFeedNoGapAfterQuietRestart(t *testing.T) {
	dir := t.TempDir()
	clk := newClock()
	s := openStore(t, dir, clk, Options{})
	mustAppend(t, s, kindEvent("k0"))
	_, cursor, _ := s.Feed(FeedHead, 0)

	clk.Advance(8 * 24 * time.Hour)
	reopened := openStore(t, dir, clk, Options{})
	for i := range 3 {
		evs, next, gap := reopened.Feed(cursor, 0)
		if gap || len(evs) != 0 || next != cursor {
			t.Fatalf("read %d = %v cursor %q gap %v, want no events, cursor %s and no gap",
				i, evs, next, gap, cursor)
		}
	}
	_, head, _ := reopened.Feed(FeedHead, 0)
	if _, _, gap := reopened.Feed(head, 0); gap {
		t.Error("a reader that started at head after the restart got a gap")
	}
}

// TestFeedGapAfterPurge reports a gap to a reader that had not read a kind
// event a purge removed, for a whole source and for a purge before a cursor,
// also after a restart, and none to a reader that had read it.
func TestFeedGapAfterPurge(t *testing.T) {
	for name, before := range map[string]func(purged event.Event) string{
		"whole source":    func(event.Event) string { return "" },
		"before a cursor": func(purged event.Event) string { return purged.ID },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			clk := newClock()
			s := openStore(t, dir, clk, Options{})
			start := mustAppend(t, s, event.Event{Source: "b", Title: "start"}).ID
			k0 := mustAppend(t, s, kindEvent("k0"))
			if _, err := s.Purge("a", before(k0)); err != nil {
				t.Fatalf("Purge: %v", err)
			}
			if evs, _, gap := s.Feed(start, 0); len(evs) != 0 || !gap {
				t.Errorf("feed = %v gap %v, want no events and a gap for the purged k0", evs, gap)
			}
			if _, _, gap := s.Feed(k0.ID, 0); gap {
				t.Error("a reader that read the purged event got a gap")
			}
			if _, _, gap := openStore(t, dir, clk, Options{}).Feed(start, 0); !gap {
				t.Error("after a restart the purge left no gap")
			}
		})
	}
}

// TestFeedGapSurvivesRestart keeps the lost mark across a restart: drops by
// the caps before it, drops by age while the service was down, and an
// unreadable mark file, which counts as a mark at the newest id loaded.
func TestFeedGapSurvivesRestart(t *testing.T) {
	// 19 appends end on a rewrite of the file, 20 one line past it.
	for _, appends := range []int{19, 20} {
		t.Run(fmt.Sprintf("caps after %d appends", appends), func(t *testing.T) {
			dir := t.TempDir()
			clk := newClock()
			opts := Options{PerSourceCap: 2, KindCap: 3}
			s := openStore(t, dir, clk, opts)
			start := mustAppend(t, s, event.Event{Source: "b", Title: "start"}).ID
			for range appends {
				mustAppend(t, s, kindEvent("k"))
			}
			if _, _, gap := s.Feed(start, 0); !gap {
				t.Fatal("no gap before the restart")
			}
			evs, _, gap := openStore(t, dir, clk, opts).Feed(start, 0)
			if !gap || len(evs) != 3 {
				t.Errorf(
					"after the restart feed = %d events gap %v, want 3 and a gap",
					len(evs),
					gap,
				)
			}
		})
	}
	t.Run("aged out while down", func(t *testing.T) {
		dir := t.TempDir()
		clk := newClock()
		opts := Options{PerSourceCap: 1, KindKeep: time.Hour}
		s := openStore(t, dir, clk, opts)
		start := mustAppend(t, s, plainEvent("start")).ID
		k0 := mustAppend(t, s, kindEvent("k0"))
		mustAppend(t, s, plainEvent("p1")) // k0 stays by age only

		clk.Advance(2 * time.Hour)
		reopened := openStore(t, dir, clk, opts) // load drops k0 by age
		if _, _, gap := reopened.Feed(start, 0); !gap {
			t.Error("a reader before k0 got no gap after load dropped it")
		}
		if _, _, gap := reopened.Feed(k0.ID, 0); gap {
			t.Error("a reader that read k0 got a gap")
		}
		if _, _, gap := openStore(t, dir, clk, opts).Feed(start, 0); !gap {
			t.Error("the second restart forgot the drop at load")
		}
	})
	t.Run("unreadable mark file", func(t *testing.T) {
		dir := t.TempDir()
		clk := newClock()
		s := openStore(t, dir, clk, Options{})
		start := mustAppend(t, s, plainEvent("start")).ID
		mustAppend(t, s, kindEvent("k0"))
		newest := mustAppend(t, s, plainEvent("p1")).ID
		if err := os.WriteFile(filepath.Join(dir, lostFile), []byte("{not json"), 0o644); err != nil {
			t.Fatalf("write mark file: %v", err)
		}

		reopened := openStore(t, dir, clk, Options{})
		if _, _, gap := reopened.Feed(start, 0); !gap {
			t.Error("a cursor below the newest id got no gap with an unreadable mark file")
		}
		if _, _, gap := reopened.Feed(newest, 0); gap {
			t.Error("a cursor at the newest id got a gap")
		}
		if got := readLostMark(t, dir); got != newest {
			t.Errorf("mark file holds %q after load, want it rewritten to %s", got, newest)
		}
	})
}

// TestLostMarkSavedOnlyWhenRaised writes the mark file once the mark rises,
// and not again on appends that drop no event with a kind.
func TestLostMarkSavedOnlyWhenRaised(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir, newClock(), Options{PerSourceCap: 1, KindCap: 1})
	k0 := mustAppend(t, s, kindEvent("k0"))
	k1 := mustAppend(t, s, kindEvent("k1")) // drops k0; the rewrite saves the mark
	if got := readLostMark(t, dir); got != k0.ID {
		t.Fatalf("mark file holds %q, want %s", got, k0.ID)
	}

	if err := os.Remove(filepath.Join(dir, lostFile)); err != nil {
		t.Fatalf("remove mark file: %v", err)
	}
	for range 5 {
		mustAppend(t, s, plainEvent("p")) // drops plain events only
	}
	if _, err := os.Stat(filepath.Join(dir, lostFile)); !os.IsNotExist(err) {
		t.Fatalf("mark file written with no rise: stat err = %v", err)
	}

	mustAppend(t, s, kindEvent("k2")) // drops k1
	if got := readLostMark(t, dir); got != k1.ID {
		t.Errorf("mark file holds %q, want %s", got, k1.ID)
	}
}

// readLostMark returns the id the mark file in dir holds.
func readLostMark(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, lostFile))
	if err != nil {
		t.Fatalf("read mark file: %v", err)
	}
	var mark struct {
		LostID string `json:"lost_id"`
	}
	if err := json.Unmarshal(raw, &mark); err != nil {
		t.Fatalf("decode mark file %q: %v", raw, err)
	}
	return mark.LostID
}

// TestFeedPlainCursor reads on from the id of an event with no kind, the
// cursor Feed hands out on a quiet stream: the events and the gap are the
// same as from a kind event's id.
func TestFeedPlainCursor(t *testing.T) {
	s := openStore(t, t.TempDir(), newClock(), Options{PerSourceCap: 1, KindCap: 1})
	mustAppend(t, s, kindEvent("k0"))
	p1 := mustAppend(t, s, plainEvent("p1"))
	k2 := mustAppend(t, s, kindEvent("k2")) // drops k0, below p1

	evs, cursor, gap := s.Feed(p1.ID, 0)
	if len(evs) != 1 || evs[0].ID != k2.ID || cursor != k2.ID || gap {
		t.Fatalf(
			"from p1 = %v cursor %q gap %v, want k2, cursor %s and no gap",
			evs,
			cursor,
			gap,
			k2.ID,
		)
	}
	p3 := mustAppend(t, s, plainEvent("p3"))
	evs, cursor, gap = s.Feed(p3.ID, 0)
	if len(evs) != 0 || cursor != p3.ID || gap {
		t.Errorf("from p3 = %v cursor %q gap %v, want nothing, cursor %s", evs, cursor, gap, p3.ID)
	}
}

// TestChangedClosesOnKindAppend closes the channel at a stored event with a
// kind only, and hands out a fresh one after: a plain event, a duplicate and
// a refused event wake no reader.
func TestChangedClosesOnKindAppend(t *testing.T) {
	s := openStore(t, t.TempDir(), newClock(), Options{})
	ch := s.Changed()
	mustAppend(t, s, event.Event{Source: "a", Title: "plain", Key: "p1"})
	select {
	case <-ch:
		t.Fatal("Changed closed at a plain append")
	default:
	}
	mustAppend(t, s, event.Event{Source: "a", Title: "t", Kind: "demo.hello", Key: "k1"})
	select {
	case <-ch:
	default:
		t.Fatal("Changed did not close at a kind append")
	}

	next := s.Changed()
	mustRepeat(t, s, event.Event{Source: "a", Title: "t", Kind: "demo.hello", Key: "k1"})
	if _, _, err := s.Append(event.Event{Source: "a", Kind: "demo.hello"}); err == nil {
		t.Fatal("an event with no title was stored")
	}
	select {
	case <-next:
		t.Error("Changed closed for a duplicate or a refused event")
	default:
	}
}
