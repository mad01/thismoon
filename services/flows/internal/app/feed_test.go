package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/events/eventstest"
	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/services/flows/internal/app/apptest"
	"github.com/mad01/thismoon/services/flows/internal/config"
	"github.com/mad01/thismoon/services/flows/internal/feed"
)

// okStep is a run step that reads the state document and prints {"ok":true}.
var okStep = sh("work", `cat >/dev/null; echo '{"ok":true}'`)

// TestEventStartsRunThatCompletes is the smallest end-to-end path: an
// event starts a run, the run completes and emits an event, and the same
// event again starts nothing.
func TestEventStartsRunThatCompletes(t *testing.T) {
	events := eventstest.Start(t)
	demo := onEvents("demo", []string{"demo.hello"}, okStep)
	demo.Emit = "demo.done"
	a := newApp(t, eventsConfig(events, demo), t.TempDir(), apptest.NewClock(time.Now()))
	run(t, a)
	following(t, a)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := notify.Send(ctx, events, demoEvent("demo.hello", "k1")); err != nil {
		t.Fatal(err)
	}
	in := runWhen(t, a, "demo.k1", hasStatus(workflow.StatusCompleted))
	var out struct {
		Steps map[string]json.RawMessage `json:"steps"`
	}
	if err := json.Unmarshal(in.Output, &out); err != nil ||
		!sameJSON(t, out.Steps["work"], json.RawMessage(`{"ok":true}`)) {
		t.Errorf("output %s: want the step's result {\"ok\":true} (%v)", in.Output, err)
	}
	done := feedOf(t, events, "demo.done")
	if len(done) != 1 || done[0].Key != "demo.k1" || done[0].Source != "flows" ||
		done[0].Tags["workflow"] != "demo" || done[0].Tags["run"] != "demo.k1" {
		t.Fatalf("demo.done events = %+v, want one from flows with key demo.k1 and its tags", done)
	}
	want := json.RawMessage(`{"run":"demo.k1","workflow":"demo","steps":{"work":{"ok":true}}}`)
	if !sameJSON(t, done[0].Data, want) {
		t.Errorf("emitted data %s, want the run, its workflow and its steps, no input: %s",
			done[0].Data, want)
	}

	// The same event again: events keeps one per source and key; from
	// another source it is a new event with the same key, the same run id.
	if err := notify.Send(ctx, events, demoEvent("demo.hello", "k1")); err != nil {
		t.Fatal(err)
	}
	again := demoEvent("demo.hello", "k1")
	again.Source = "other"
	handled(t, a, post(t, events, again))
	if runs := runsOf(t, a, "demo"); len(runs) != 1 {
		t.Errorf("runs = %d, want the one run demo.k1", len(runs))
	}
}

// TestChainOfThreeDoesNotGrow: workflows that start on the kind the one
// before emits run in turn, each with the event of the one before as its
// input, and each emits its run, workflow and steps without its input: the
// data of the third hop holds no copy of the first two.
func TestChainOfThreeDoesNotGrow(t *testing.T) {
	events := eventstest.Start(t)
	first := onEvents("first", []string{"demo.hello"}, okStep)
	first.Emit = "first.done"
	second := onEvents("second", []string{"first.done"}, okStep)
	second.Emit = "second.done"
	third := onEvents("third", []string{"second.done"}, okStep)
	third.Emit = "third.done"
	a := newApp(t, eventsConfig(events, first, second, third), t.TempDir(),
		apptest.NewClock(time.Now()))
	run(t, a)
	following(t, a)

	post(t, events, demoEvent("demo.hello", "k1"))
	runWhen(t, a, "third.second.first.k1", hasStatus(workflow.StatusCompleted))
	secondRun := runWhen(t, a, "second.first.k1", hasStatus(workflow.StatusCompleted))
	var doc struct {
		Input struct {
			Kind string          `json:"kind"`
			Data json.RawMessage `json:"data"`
		} `json:"input"`
	}
	if err := json.Unmarshal(secondRun.Output, &doc); err != nil {
		t.Fatal(err)
	}
	if want := json.RawMessage(`{"run":"first.k1","workflow":"first","steps":{"work":{"ok":true}}}`); doc.Input.Kind != "first.done" ||
		!sameJSON(t, doc.Input.Data, want) {
		t.Errorf(
			"second run's input = %s %s, want first.done with %s",
			doc.Input.Kind,
			doc.Input.Data,
			want,
		)
	}
	for kind, want := range map[string]string{
		"first.done":  `{"run":"first.k1","workflow":"first","steps":{"work":{"ok":true}}}`,
		"second.done": `{"run":"second.first.k1","workflow":"second","steps":{"work":{"ok":true}}}`,
		"third.done":  `{"run":"third.second.first.k1","workflow":"third","steps":{"work":{"ok":true}}}`,
	} {
		eventually(t, kind+" is emitted", func() bool { return len(feedOf(t, events, kind)) == 1 })
		if got := feedOf(t, events, kind)[0].Data; !sameJSON(t, got, json.RawMessage(want)) {
			t.Errorf("%s data = %s, want %s", kind, got, want)
		}
	}
}

// TestOversizedStepsAreLeftOut: step results that would take the emitted
// data over its cap, counted as encoded JSON, where each '<' takes six
// bytes, are left out, and the data says so; the run completes.
func TestOversizedStepsAreLeftOut(t *testing.T) {
	events := eventstest.Start(t)
	// 60 KiB of '<' as one JSON string: under the 64 KiB result cap, but
	// six times that once encoded.
	big := sh(
		"big",
		`cat >/dev/null; printf '"'; head -c 61440 /dev/zero | tr '\0' '<'; printf '"'`,
	)
	demo := flowDef("demo", 1, big)
	demo.Emit = "demo.done"
	a := newApp(t, eventsConfig(events, demo), t.TempDir(), apptest.NewClock(time.Now()))
	run(t, a)

	runWhen(t, a, start(t, a, "demo", "k1"), hasStatus(workflow.StatusCompleted))
	done := feedOf(t, events, "demo.done")
	want := json.RawMessage(`{"run":"demo.k1","workflow":"demo","steps_left_out":true}`)
	if len(done) != 1 || !sameJSON(t, done[0].Data, want) {
		t.Fatalf("demo.done events = %+v, want one with data %s", done, want)
	}
}

// TestEventWithoutKeyStartsARunByItsID: with no key, the event's id keys
// the run.
func TestEventWithoutKeyStartsARunByItsID(t *testing.T) {
	events := eventstest.Start(t)
	a := newApp(t, eventsConfig(events, onEvents("demo", []string{"demo.hello"}, waitStep("ack"))),
		t.TempDir(), apptest.NewClock(time.Now()))
	run(t, a)
	following(t, a)

	id := post(t, events, demoEvent("demo.hello", ""))
	runWhen(t, a, "demo."+id, waitingAt("ack"))
}

// TestOnMatchesExactAndPrefix: an `on` entry matches its kind exactly, or
// every kind after its prefix when it ends in ".*"; an event with no kind
// never reaches flows.
func TestOnMatchesExactAndPrefix(t *testing.T) {
	events := eventstest.Start(t)
	a := newApp(t, eventsConfig(events,
		onEvents("any", []string{"demo.*"}, waitStep("ack")),
		onEvents("exact", []string{"demo.hello"}, waitStep("ack")),
	), t.TempDir(), apptest.NewClock(time.Now()))
	run(t, a)
	following(t, a)

	post(t, events, demoEvent("", "k0"))
	post(t, events, demoEvent("demo.hello", "k1"))
	post(t, events, demoEvent("demo.other", "k2"))
	handled(t, a, post(t, events, demoEvent("other.thing", "k3")))

	for name, want := range map[string][]string{
		"any":   {"any.k1", "any.k2"},
		"exact": {"exact.k1"},
	} {
		runs := runsOf(t, a, name)
		if got := ids(runs); !reflect.DeepEqual(got, want) {
			t.Errorf("runs of %s = %v, want %v", name, got, want)
		}
	}
}

// TestWakeByTag: an event a wake matches sends itself to the waiting run
// its tag names; a wake for a finished run, a run that does not exist and
// an event without the tag are skipped and counted.
func TestWakeByTag(t *testing.T) {
	events := eventstest.Start(t)
	ack := onEvents("ack", []string{"demo.ask"}, waitStep("reply"))
	ack.Wakes = []config.Wake{{Kind: "demo.reply", Wait: "reply", Tag: "subject"}}
	a := newApp(t, eventsConfig(events, ack), t.TempDir(), apptest.NewClock(time.Now()))
	run(t, a)
	following(t, a)

	post(t, events, demoEvent("demo.ask", "s1"))
	runWhen(t, a, "ack.s1", waitingAt("reply"))
	post(t, events, tagged(demoEvent("demo.reply", "r1"), "subject", "s1"))
	in := runWhen(t, a, "ack.s1", hasStatus(workflow.StatusCompleted))
	var doc struct {
		Steps struct {
			Reply struct {
				Key string `json:"key"`
			} `json:"reply"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(in.Output, &doc); err != nil || doc.Steps.Reply.Key != "r1" {
		t.Errorf("output %s: want the reply event r1 as the wait's value (%v)", in.Output, err)
	}

	post(t, events, tagged(demoEvent("demo.reply", "r2"), "subject", "s1"))
	post(t, events, tagged(demoEvent("demo.reply", "r3"), "subject", "nobody"))
	handled(t, a, post(t, events, demoEvent("demo.reply", "r4")))
	want := app.Skipped{Finished: 1, NotFound: 1, NoTag: 1}
	if got := a.State().Feed.Skipped; got != want {
		t.Errorf("skipped = %+v, want %+v", got, want)
	}
}

// TestNoCursorStartsAtTheHead: with cursor.json gone, serve starts at the
// head of the feed and starts nothing for the events already there.
func TestNoCursorStartsAtTheHead(t *testing.T) {
	events := eventstest.Start(t)
	stateDir := t.TempDir()
	cfg := eventsConfig(events, onEvents("demo", []string{"demo.hello"}, waitStep("ack")))
	a := newApp(t, cfg, stateDir, apptest.NewClock(time.Now()))
	stop := run(t, a)
	following(t, a)
	handled(t, a, post(t, events, demoEvent("demo.hello", "k1")))
	stop()

	missed := post(t, events, demoEvent("demo.hello", "k2"))
	if err := os.Remove(filepath.Join(stateDir, "cursor.json")); err != nil {
		t.Fatal(err)
	}
	a = newApp(t, cfg, stateDir, apptest.NewClock(time.Now()))
	run(t, a)
	following(t, a)
	if after := a.State().Feed.After; after < missed {
		t.Errorf("cursor after the restart = %q, want the head, at or past %q", after, missed)
	}
	handled(t, a, post(t, events, demoEvent("demo.hello", "k3")))
	if got := ids(runsOf(t, a, "demo")); !reflect.DeepEqual(got, []string{"demo.k1", "demo.k3"}) {
		t.Errorf("runs = %v, want demo.k1 and demo.k3: none for the event before the head", got)
	}
}

// TestRewoundCursorStartsNothingTwice: a cursor moved back before handled
// events replays them: the start finds its run and starts nothing, and the
// wake sends the same value again to a run that has passed that wait.
func TestRewoundCursorStartsNothingTwice(t *testing.T) {
	events := eventstest.Start(t)
	stateDir := t.TempDir()
	ack := onEvents("ack", []string{"demo.ask"}, waitStep("reply"), waitStep("close"))
	ack.Wakes = []config.Wake{{Kind: "demo.reply", Wait: "reply", Tag: "subject"}}
	cfg := eventsConfig(events, ack)
	a := newApp(t, cfg, stateDir, apptest.NewClock(time.Now()))
	stop := run(t, a)
	following(t, a)
	before := a.State().Feed.After

	post(t, events, demoEvent("demo.ask", "s1"))
	last := post(t, events, tagged(demoEvent("demo.reply", "r1"), "subject", "s1"))
	first := runWhen(t, a, "ack.s1", waitingAt("close"))
	handled(t, a, last)
	stop()

	writeCursor(t, stateDir, before)
	a = newApp(t, cfg, stateDir, apptest.NewClock(time.Now()))
	run(t, a)
	handled(t, a, last)
	runs := runsOf(t, a, "ack")
	if len(runs) != 1 || runs[0].Status != workflow.StatusWaiting || runs[0].Wait != "close" {
		t.Fatalf("runs = %+v, want the one run, still waiting at close", runs)
	}
	if !sameJSON(t, runs[0].Output, first.Output) {
		t.Errorf(
			"output after the replay = %s, want it unchanged: %s",
			runs[0].Output,
			first.Output,
		)
	}
	if got, want := a.State().Feed.Skipped, (app.Skipped{Exists: 1}); got != want {
		t.Errorf("skipped = %+v, want %+v: the replayed start finds its run", got, want)
	}
}

// TestStoreFaultKeepsTheCursor: a store fault on the second event of a
// page leaves the cursor before the page; once the fault is gone the page
// is handled again and each run exists once.
func TestStoreFaultKeepsTheCursor(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	events := eventstest.Start(t)
	stateDir := t.TempDir()
	cfg := eventsConfig(events,
		onEvents("a", []string{"demo.a"}, waitStep("ack")),
		onEvents("b", []string{"demo.b"}, waitStep("ack")),
	)
	a := newApp(t, cfg, stateDir, apptest.NewClock(time.Now()))
	stop := run(t, a)
	following(t, a)
	before := a.State().Feed.After
	stop()

	runsB := filepath.Join(stateDir, "runs", "b")
	if err := os.Chmod(runsB, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(runsB, 0o700) })
	post(t, events, demoEvent("demo.a", "k1"))
	last := post(t, events, demoEvent("demo.b", "k2"))
	start := time.Now()
	clock := apptest.NewClock(start)
	a = newApp(t, cfg, stateDir, clock)
	run(t, a)
	// The reader has failed, and waits to try again.
	eventually(t, "the feed fails and waits", func() bool {
		return a.State().Feed.Error != "" && retrying(clock, start)
	})
	if got := readCursor(t, stateDir); got != before {
		t.Errorf("cursor after the fault = %q, want it unmoved at %q", got, before)
	}
	if _, err := a.Get("a.k1"); err != nil {
		t.Errorf("a.k1, started before the fault: %v", err)
	}

	if err := os.Chmod(runsB, 0o700); err != nil {
		t.Fatal(err)
	}
	clock.Add(feed.RetryAfter)
	handled(t, a, last)
	for _, name := range []string{"a", "b"} {
		if n := len(runsOf(t, a, name)); n != 1 {
			t.Errorf("runs of %s = %d, want 1", name, n)
		}
	}
	if st := a.State().Feed; st.Error != "" {
		t.Errorf("feed error after the retry = %q, want none", st.Error)
	}
}

// TestEventsDownAtStart: serve starts with events down, shows the error,
// and once events is up reads from the head and handles new events.
func TestEventsDownAtStart(t *testing.T) {
	events := eventstest.Start(t)
	sw := newSwitch(t, events)
	before := post(t, events, demoEvent("demo.hello", "k0"))
	start := time.Now()
	clock := apptest.NewClock(start)
	a := newApp(t, eventsConfig(sw.url, onEvents("demo", []string{"demo.hello"}, waitStep("ack"))),
		t.TempDir(), clock)
	run(t, a)
	eventually(t, "the feed fails and waits", func() bool {
		return a.State().Feed.Error != "" && retrying(clock, start)
	})
	if st := a.State().Feed; !strings.Contains(st.Error, "503") || !st.ReadAt.IsZero() {
		t.Errorf("feed state = %+v, want the 503 and no read", st)
	}

	sw.set(modeUp)
	clock.Add(feed.RetryAfter)
	following(t, a)
	if st := a.State().Feed; st.Error != "" || st.After < before {
		t.Errorf("feed state = %+v, want no error and the head, at or past %q", st, before)
	}
	post(t, events, demoEvent("demo.hello", "k1"))
	runWhen(t, a, "demo.k1", waitingAt("ack"))
	if _, err := a.Get("demo.k0"); err == nil {
		t.Error("demo.k0 exists; the event before the first read must start nothing")
	}
}

// TestSkipsAreCounted: a run id over 128 chars, a tag that makes no valid
// run id and an event older than prune_after start and wake nothing, are
// counted, and the cursor still moves past them.
func TestSkipsAreCounted(t *testing.T) {
	events := eventstest.Start(t)
	demo := onEvents("demo", []string{"demo.hello"}, waitStep("ack"))
	demo.Wakes = []config.Wake{{Kind: "demo.reply", Wait: "ack", Tag: "subject"}}
	cfg := eventsConfig(events, demo)
	cfg.PruneAfter = time.Hour
	clock := apptest.NewClock(time.Now())
	a := newApp(t, cfg, t.TempDir(), clock)
	run(t, a)
	following(t, a)

	post(t, events, demoEvent("demo.hello", strings.Repeat("k", 124))) // demo. + 124 = 129
	handled(t, a, post(t, events, tagged(demoEvent("demo.reply", "r1"), "subject", "Not Valid")))
	if got, want := a.State().Feed.Skipped, (app.Skipped{BadID: 2}); got != want {
		t.Errorf("skipped = %+v, want %+v", got, want)
	}

	clock.Add(2 * time.Hour)
	handled(t, a, post(t, events, demoEvent("demo.hello", "k2")))
	if got, want := a.State().Feed.Skipped, (app.Skipped{BadID: 2, TooOld: 1}); got != want {
		t.Errorf("skipped = %+v, want %+v", got, want)
	}
	if runs := runsOf(t, a, "demo"); len(runs) != 0 {
		t.Errorf("runs = %v, want none", ids(runs))
	}
}

// TestStartOfAnExistingRunIsCounted: an event whose run exists, started
// by hand under the event's key or by the same kind and key from another
// source, starts nothing and counts as exists.
func TestStartOfAnExistingRunIsCounted(t *testing.T) {
	events := eventstest.Start(t)
	a := newApp(t, eventsConfig(events, onEvents("demo", []string{"demo.hello"}, waitStep("ack"))),
		t.TempDir(), apptest.NewClock(time.Now()))
	run(t, a)
	following(t, a)

	start(t, a, "demo", "k1")
	handled(t, a, post(t, events, demoEvent("demo.hello", "k1")))
	other := demoEvent("demo.hello", "k1")
	other.Source = "other"
	handled(t, a, post(t, events, other))
	if got, want := a.State().Feed.Skipped, (app.Skipped{Exists: 2}); got != want {
		t.Errorf("skipped = %+v, want %+v", got, want)
	}
	if runs := runsOf(t, a, "demo"); len(runs) != 1 {
		t.Errorf("runs = %v, want the one run", ids(runs))
	}
}

// TestGapShowsInTheFeedState: a gap the feed reports stays in the state,
// with its time.
func TestGapShowsInTheFeedState(t *testing.T) {
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch reads.Add(1) {
		case 1:
			_, _ = w.Write([]byte(`{"events":[],"cursor":"00000000000000000001-0000","gap":false}`))
		case 2:
			_, _ = w.Write(
				[]byte(`{"events":[{"id":"00000000000000000002-0000","kind":"other.x"}],` +
					`"cursor":"00000000000000000002-0000","gap":true}`),
			)
		default:
			<-r.Context().Done()
		}
	}))
	t.Cleanup(srv.Close)
	a := newApp(t, eventsConfig(srv.URL, onEvents("demo", []string{"demo.hello"}, waitStep("ack"))),
		t.TempDir(), apptest.NewClock(time.Now()))
	run(t, a)
	handled(t, a, "00000000000000000002-0000")
	if st := a.State().Feed; !st.Gap || st.GapAt.IsZero() {
		t.Errorf("feed state = %+v, want the gap with its time", st)
	}
}

// TestUnreadableCursorLeavesTheFeedUnread: serve runs with a cursor file
// it cannot read, says so in the feed state, and reads no feed.
func TestUnreadableCursorLeavesTheFeedUnread(t *testing.T) {
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		http.Error(w, "unexpected", http.StatusTeapot)
	}))
	t.Cleanup(srv.Close)
	stateDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(stateDir, "cursor.json"), []byte("{after"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := newApp(t, eventsConfig(srv.URL, flowDef("demo", 1, okStep)), stateDir, nil)
	run(t, a)
	runWhen(t, a, start(t, a, "demo", "k1"), hasStatus(workflow.StatusCompleted))
	if st := a.State().Feed; !strings.Contains(st.Error, "cursor") {
		t.Errorf("feed error = %q, want it to name the cursor", st.Error)
	}
	if n := reads.Load(); n != 0 {
		t.Errorf("feed reads = %d, want none", n)
	}
}

// TestEmitIsTriedAgain: an emit that events refuses, or takes but whose
// answer is lost, is tried again until it lands; the run completes after
// it, and the feed holds one event.
func TestEmitIsTriedAgain(t *testing.T) {
	events := eventstest.Start(t)
	sw := newSwitch(t, events)
	demo := flowDef("demo", 1, okStep)
	demo.Emit = "demo.done"
	clock := apptest.NewClock(time.Now())
	a := newApp(t, eventsConfig(sw.url, demo), t.TempDir(), clock)
	run(t, a)

	id := start(t, a, "demo", "k1")
	in := runWhen(t, a, id, func(in workflow.Info) bool { return !in.WakeAt.IsZero() })
	sw.set(modeLost)
	clock.Add(in.WakeAt.Sub(clock.Now()))
	runWhen(t, a, id, func(next workflow.Info) bool { return next.WakeAt.After(in.WakeAt) })
	if n := len(feedOf(t, events, "demo.done")); n != 1 {
		t.Fatalf("demo.done events after the lost answer = %d, want 1", n)
	}

	sw.set(modeUp)
	clock.Add(time.Hour)
	runWhen(t, a, id, hasStatus(workflow.StatusCompleted))
	if n := len(feedOf(t, events, "demo.done")); n != 1 {
		t.Errorf("demo.done events = %d, want 1", n)
	}
}

// TestEmitRefusalIsFinal: an emit that events refuses with a 4xx that a
// retry cannot change fails the run after one try, with the refusal as
// its error.
func TestEmitRefusalIsFinal(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusRequestEntityTooLarge} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			events, posts := refusingEvents(t, eventstest.Start(t), status)
			demo := flowDef("demo", 1, okStep)
			demo.Emit = "demo.done"
			a := newApp(t, eventsConfig(events, demo), t.TempDir(), apptest.NewClock(time.Now()))
			run(t, a)

			in := runWhen(t, a, start(t, a, "demo", "k1"), hasStatus(workflow.StatusFailed))
			if want := "events service returned " + strconv.Itoa(status); !strings.Contains(
				in.Error,
				want,
			) {
				t.Errorf("error %q does not hold %q", in.Error, want)
			}
			if n := posts.Load(); n != 1 {
				t.Errorf("emit tries = %d, want 1", n)
			}
		})
	}
}

// TestEmitRetriesA503: an emit that events answers with a 503 waits for
// its next try, and tries again when that time comes.
func TestEmitRetriesA503(t *testing.T) {
	events, posts := refusingEvents(t, eventstest.Start(t), http.StatusServiceUnavailable)
	demo := flowDef("demo", 1, okStep)
	demo.Emit = "demo.done"
	clock := apptest.NewClock(time.Now())
	a := newApp(t, eventsConfig(events, demo), t.TempDir(), clock)
	run(t, a)

	id := start(t, a, "demo", "k1")
	in := runWhen(t, a, id, func(in workflow.Info) bool { return !in.WakeAt.IsZero() })
	if in.Status != workflow.StatusWaiting || posts.Load() != 1 {
		t.Fatalf(
			"after one 503: status %s, %d tries; want waiting after 1",
			in.Status,
			posts.Load(),
		)
	}
	clock.Add(in.WakeAt.Sub(clock.Now()))
	eventually(t, "a second try", func() bool { return posts.Load() == 2 })
	runWhen(t, a, id, func(next workflow.Info) bool {
		return next.Status == workflow.StatusWaiting && next.WakeAt.After(in.WakeAt)
	})
}

// refusingEvents stands in front of an events service: it answers each
// POST with status, counting them, and passes every other request on.
func refusingEvents(t *testing.T, events string, status int) (string, *atomic.Int32) {
	t.Helper()
	proxy := proxyTo(t, events)
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			proxy.ServeHTTP(w, r)
			return
		}
		posts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":"refused by the test"}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &posts
}

// TestRunEndsWithAHeldReadOpen: Run returns at once when ctx ends while
// the reader holds a read open, and leaves no goroutine behind.
func TestRunEndsWithAHeldReadOpen(t *testing.T) {
	before := runtime.NumGoroutine()
	t.Run("run", func(t *testing.T) {
		held := make(chan struct{}, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("after") == "head" {
				_, _ = w.Write([]byte(`{"events":[],"cursor":"","gap":false}`))
				return
			}
			held <- struct{}{}
			<-r.Context().Done()
		}))
		t.Cleanup(srv.Close)
		a := newApp(
			t,
			eventsConfig(srv.URL, onEvents("demo", []string{"demo.hello"}, waitStep("ack"))),
			t.TempDir(),
			nil,
		)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.Run(ctx)
		}()
		<-held
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not return with a held read open")
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before {
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<16)
			t.Fatalf("%d goroutines left, %d before:\n%s",
				runtime.NumGoroutine(), before, buf[:runtime.Stack(buf, true)])
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// onEvents is workflow name with one worker, started by the kinds on.
func onEvents(name string, on []string, steps ...config.Step) config.Workflow {
	def := flowDef(name, 1, steps...)
	def.On = on
	return def
}

// eventsConfig declares defs over the events service at base, with the
// default prune_after.
func eventsConfig(base string, defs ...config.Workflow) config.Config {
	return config.Config{EventsURL: base, PruneAfter: config.DefaultPruneAfter, Workflows: defs}
}

// demoEvent is an event of the source demo with kind and key.
func demoEvent(kind, key string) notify.Event {
	return notify.Event{Source: "demo", Title: "demo event", Kind: kind, Key: key}
}

// tagged returns ev with the tag name set to value.
func tagged(ev notify.Event, name, value string) notify.Event {
	ev.Tags = map[string]string{name: value}
	return ev
}

func waitingAt(name string) func(workflow.Info) bool {
	return func(in workflow.Info) bool { return in.Status == workflow.StatusWaiting && in.Wait == name }
}

// post stores ev in the events service at base and returns its id.
func post(t *testing.T, base string, ev notify.Event) string {
	t.Helper()
	body, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(base+"/api/events", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.ID == "" {
		t.Fatalf("POST event: %d, %v", resp.StatusCode, err)
	}
	return out.ID
}

// feedEvent is an event as the feed serves it.
type feedEvent struct {
	ID     string            `json:"id"`
	Source string            `json:"source"`
	Kind   string            `json:"kind"`
	Key    string            `json:"key"`
	Tags   map[string]string `json:"tags"`
	Data   json.RawMessage   `json:"data"`
}

// feedOf returns the events of kind the events service at base holds.
func feedOf(t *testing.T, base, kind string) []feedEvent {
	t.Helper()
	resp, err := http.Get(base + "/api/feed?limit=1000")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var page struct {
		Events []feedEvent `json:"events"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	var out []feedEvent
	for _, ev := range page.Events {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

// following waits until a has read the feed once, so an event posted
// after it is read after the cursor, not skipped as older than the head.
func following(t *testing.T, a *app.App) {
	t.Helper()
	eventually(
		t,
		"a first read of the feed",
		func() bool { return !a.State().Feed.ReadAt.IsZero() },
	)
}

// handled waits until a's feed cursor reaches the event id.
func handled(t *testing.T, a *app.App, id string) {
	t.Helper()
	eventually(t, "the feed handles "+id, func() bool { return a.State().Feed.After >= id })
}

func runsOf(t *testing.T, a *app.App, name string) []workflow.Info {
	t.Helper()
	runs, err := a.List(app.Filter{Workflow: name})
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

func ids(runs []workflow.Info) []string {
	out := []string{}
	for _, in := range runs {
		out = append(out, in.ID)
	}
	return out
}

func writeCursor(t *testing.T, stateDir, after string) {
	t.Helper()
	data, err := json.Marshal(map[string]string{"after": after})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "cursor.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readCursor(t *testing.T, stateDir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(stateDir, "cursor.json"))
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		After string `json:"after"`
	}
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	return c.After
}

// sameJSON reports whether a and b hold the same JSON value.
func sameJSON(t *testing.T, a, b json.RawMessage) bool {
	t.Helper()
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		return false
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}

// retrying reports whether the feed reader waits to read again: its
// alarm, RetryAfter after start on a clock that has not moved, is set.
// The prune loop sets an alarm of its own, so a count of alarms does not
// tell.
func retrying(clock *apptest.Clock, start time.Time) bool {
	return slices.ContainsFunc(clock.Alarms(), start.Add(feed.RetryAfter).Equal)
}

// eventually fails the test unless cond holds within ten seconds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// The modes of a switch in front of an events service.
const (
	modeDown int32 = iota // every request gets 503
	modeLost              // a POST reaches events, but its answer is a 503
	modeUp                // every request reaches events
)

// eventsSwitch stands in front of an events service and passes requests
// on, or not, by its mode. It starts down.
type eventsSwitch struct {
	url  string
	mode atomic.Int32
}

func newSwitch(t *testing.T, events string) *eventsSwitch {
	t.Helper()
	proxy := proxyTo(t, events)
	sw := &eventsSwitch{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode := sw.mode.Load(); {
		case mode == modeDown:
			http.Error(w, `{"error":"down"}`, http.StatusServiceUnavailable)
		case mode == modeLost && r.Method == http.MethodPost:
			proxy.ServeHTTP(httptest.NewRecorder(), r)
			http.Error(w, `{"error":"answer lost"}`, http.StatusServiceUnavailable)
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	sw.url = srv.URL
	return sw
}

func (sw *eventsSwitch) set(mode int32) { sw.mode.Store(mode) }

// proxyTo passes a request on to the events service at events with that
// service's address as its Host, as d-man's proxy does: events refuses a
// Host that is not its own, and httputil.NewSingleHostReverseProxy keeps
// the Host the request came in with.
func proxyTo(t *testing.T, events string) *httputil.ReverseProxy {
	t.Helper()
	target, err := url.Parse(events)
	if err != nil {
		t.Fatal(err)
	}
	return &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) { pr.SetURL(target) }}
}
