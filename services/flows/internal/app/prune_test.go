package app_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mad01/moon-kit/workflow"
	"github.com/mad01/thismoon/services/events/eventstest"
	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/services/flows/internal/app/apptest"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

// TestPruneRemovesFinishedRunsOlderThanPruneAfter: a pass removes the
// completed, failed and cancelled runs whose last change is older than
// prune_after, in every workflow, with their files; a run exactly that
// old, a newer one and an unfinished one stay.
func TestPruneRemovesFinishedRunsOlderThanPruneAfter(t *testing.T) {
	clock := apptest.NewClock(t0)
	stateDir := t.TempDir()
	cfg := config.Config{PruneAfter: time.Hour, Workflows: []config.Workflow{
		flowDef("demo", 4, waitStep("ack")),
		flowDef("other", 1, sh("work", "exit 1")),
	}}
	a := newApp(t, cfg, stateDir, clock)
	run(t, a)
	passAt(t, a, clock, t0)

	done, gone := start(t, a, "demo", "done"), start(t, a, "demo", "gone")
	live, bad := start(t, a, "demo", "live"), start(t, a, "other", "bad")
	for _, id := range []string{done, gone, live} {
		runWhen(t, a, id, waitingAt("ack"))
	}
	send(t, a, done)
	if err := a.Cancel(gone, "demo"); err != nil {
		t.Fatal(err)
	}
	runWhen(t, a, done, hasStatus(workflow.StatusCompleted))
	runWhen(t, a, gone, hasStatus(workflow.StatusCancelled))
	runWhen(t, a, bad, hasStatus(workflow.StatusFailed))

	// Exactly prune_after old is not older than it.
	clock.Add(time.Hour)
	passAt(t, a, clock, t0.Add(time.Hour))
	if got := a.State().Prune; got.Removed != 0 {
		t.Fatalf("prune at the limit = %+v, want nothing removed", got)
	}
	fresh := start(t, a, "demo", "fresh")
	runWhen(t, a, fresh, waitingAt("ack"))
	send(t, a, fresh)
	runWhen(t, a, fresh, hasStatus(workflow.StatusCompleted))

	clock.Add(time.Hour)
	passAt(t, a, clock, t0.Add(2*time.Hour))
	want := app.PruneState{At: t0.Add(2 * time.Hour), Removed: 3}
	if got := a.State().Prune; got != want {
		t.Errorf("prune state = %+v, want %+v", got, want)
	}
	for _, id := range []string{done, gone, bad} {
		if _, err := a.Get(id); !errors.Is(err, workflow.ErrNotFound) {
			t.Errorf("Get(%s) after the prune = %v, want not found", id, err)
		}
		name, _, _ := strings.Cut(id, ".")
		path := filepath.Join(stateDir, "runs", name, id+".json")
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s after the prune: %v, want it gone", path, err)
		}
	}
	all, err := a.List(app.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ids(all), []string{live, fresh}; !slices.Equal(got, want) {
		t.Errorf("runs after the prune = %v, want %v", got, want)
	}
	st := a.State()
	if d, o := st.Workflows[0], st.Workflows[1]; d.Waiting != 1 ||
		d.Pending+d.Running+d.Held != 0 ||
		o.Pending+o.Running+o.Waiting+o.Held != 0 {
		t.Errorf("state counts = %+v, want only demo.live, waiting", st.Workflows)
	}
}

// TestPruneRunsHourly: after the pass at start-up, a pass runs each time
// the clock reaches the next hour, and nothing is removed in between,
// also once a run is older than prune_after.
func TestPruneRunsHourly(t *testing.T) {
	clock := apptest.NewClock(t0)
	cfg := config.Config{
		PruneAfter: 2 * time.Hour,
		Workflows:  []config.Workflow{flowDef("demo", 1, okStep)},
	}
	a := newApp(t, cfg, t.TempDir(), clock)
	run(t, a)
	passAt(t, a, clock, t0)
	id := start(t, a, "demo", "k1")
	runWhen(t, a, id, hasStatus(workflow.StatusCompleted))

	for hour := 1; hour <= 2; hour++ {
		clock.Add(time.Hour)
		passAt(t, a, clock, t0.Add(time.Duration(hour)*time.Hour))
		if _, err := a.Get(id); err != nil {
			t.Fatalf("run after the pass of hour %d: %v, want it kept", hour, err)
		}
	}

	clock.Add(30 * time.Minute) // older than prune_after, but no pass is due
	if _, err := a.Get(id); err != nil {
		t.Fatalf("run between passes: %v, want it kept", err)
	}
	if got := a.State().Prune.At; !got.Equal(t0.Add(2 * time.Hour)) {
		t.Errorf("last pass at %v between passes, want %v", got, t0.Add(2*time.Hour))
	}

	clock.Add(30 * time.Minute)
	passAt(t, a, clock, t0.Add(3*time.Hour))
	if _, err := a.Get(id); !errors.Is(err, workflow.ErrNotFound) {
		t.Errorf("run after the pass of hour 3: %v, want not found", err)
	}
	if got := a.State().Prune.Removed; got != 1 {
		t.Errorf("removed = %d, want 1", got)
	}
}

// TestPruneAfterZeroKeepsEveryRun: a prune_after of zero runs no pass,
// as the dispatcher then lets an event of any age start a run.
func TestPruneAfterZeroKeepsEveryRun(t *testing.T) {
	clock := apptest.NewClock(t0)
	a := newApp(
		t,
		config.Config{Workflows: []config.Workflow{flowDef("demo", 1, okStep)}},
		t.TempDir(),
		clock,
	)
	run(t, a)
	id := start(t, a, "demo", "k1")
	runWhen(t, a, id, hasStatus(workflow.StatusCompleted))

	clock.Add(1000 * time.Hour)
	later := start(t, a, "demo", "k2") // the loops still run
	runWhen(t, a, later, hasStatus(workflow.StatusCompleted))
	if _, err := a.Get(id); err != nil {
		t.Errorf("run after 1000h with prune_after 0: %v, want it kept", err)
	}
	if got := a.State().Prune; got != (app.PruneState{}) {
		t.Errorf("prune state = %+v, want no pass", got)
	}
	if alarms := clock.Alarms(); len(alarms) != 0 {
		t.Errorf("alarms = %v, want none: no prune pass is due", alarms)
	}
}

// TestPruneSkipsARefusedRunAndGoesOn: a parent Remove refuses while its
// child is kept stays, and the pass still removes the rest; once the child
// is due, one pass removes the child, then the parent in a later round.
func TestPruneSkipsARefusedRunAndGoesOn(t *testing.T) {
	stateDir := t.TempDir()
	// The child is created before the parent, so the newest-first order
	// tries the parent first and only a second round can remove it.
	writeRun(t, stateDir, runRecord{
		ID: "demo.parent", Status: workflow.StatusCompleted,
		Created: t0.Add(-3 * time.Hour), Updated: t0.Add(-2 * time.Hour), HasChildren: true,
	})
	writeRun(t, stateDir, runRecord{
		ID: "demo.child", Parent: "demo.parent",
		Status: workflow.StatusCompleted, Created: t0.Add(-4 * time.Hour), Updated: t0,
	})
	writeRun(t, stateDir, runRecord{
		ID: "demo.plain", Status: workflow.StatusFailed,
		Created: t0.Add(-5 * time.Hour), Updated: t0.Add(-2 * time.Hour),
	})
	clock := apptest.NewClock(t0)
	cfg := config.Config{
		PruneAfter: time.Hour,
		Workflows:  []config.Workflow{flowDef("demo", 1, okStep)},
	}
	a := newApp(t, cfg, stateDir, clock)
	run(t, a)

	passAt(t, a, clock, t0)
	if got, want := a.State().Prune, (app.PruneState{At: t0, Removed: 1, Refused: 1}); got != want {
		t.Errorf("first pass = %+v, want %+v", got, want)
	}
	if got := ids(runsOf(t, a, "demo")); !slices.Equal(got, []string{"demo.child", "demo.parent"}) {
		t.Errorf("runs after the first pass = %v, want the child and its parent", got)
	}

	clock.Add(2 * time.Hour)
	passAt(t, a, clock, t0.Add(2*time.Hour))
	want := app.PruneState{At: t0.Add(2 * time.Hour), Removed: 2}
	if got := a.State().Prune; got != want {
		t.Errorf("second pass = %+v, want %+v", got, want)
	}
	if runs := runsOf(t, a, "demo"); len(runs) != 0 {
		t.Errorf("runs after the second pass = %v, want none", ids(runs))
	}
}

// TestPrunedRunIsNotStartedAgainByItsEvent: the prune boundary and the
// dispatcher's age check together. An event exactly prune_after old
// still starts its run; a run pruned for being older than prune_after is
// not started again when its event is read again, since that event is
// older still.
func TestPrunedRunIsNotStartedAgainByItsEvent(t *testing.T) {
	events := eventstest.Start(t)
	stateDir := t.TempDir()
	cfg := eventsConfig(events, onEvents("demo", []string{"demo.hello"}, okStep))
	cfg.PruneAfter = time.Hour

	a := newApp(t, cfg, stateDir, apptest.NewClock(time.Now()))
	stop := run(t, a)
	following(t, a)
	handled(t, a, post(t, events, demoEvent("demo.hello", "k1")))
	runWhen(t, a, "demo.k1", hasStatus(workflow.StatusCompleted))
	stop()

	// k2 comes while serve is down, and serve comes back exactly
	// prune_after after it: k2 starts, and k1, last changed before k2's
	// event, is pruned.
	id2 := post(t, events, demoEvent("demo.hello", "k2"))
	at := eventTime(t, events, id2).Add(time.Hour)
	a = newApp(t, cfg, stateDir, apptest.NewClock(at))
	stop = run(t, a)
	runWhen(t, a, "demo.k2", hasStatus(workflow.StatusCompleted))
	eventually(t, "the prune of demo.k1", func() bool {
		_, err := a.Get("demo.k1")
		return errors.Is(err, workflow.ErrNotFound)
	})
	stop()

	// The whole feed again: k1's event is too old to start its run.
	writeCursor(t, stateDir, "")
	a = newApp(t, cfg, stateDir, apptest.NewClock(at))
	run(t, a)
	handled(t, a, id2)
	if got := ids(runsOf(t, a, "demo")); !slices.Equal(got, []string{"demo.k2"}) {
		t.Errorf("runs after the replay = %v, want demo.k2 only", got)
	}
	if got := a.State().Feed.Skipped.TooOld; got != 1 {
		t.Errorf("skipped as too old = %d, want 1 (k1's event)", got)
	}
}

// passAt waits until the prune pass at the clock time at has ended and
// the loop waits for the next one, PruneEvery later. The other loops set
// no alarm in these tests, so the clock can then be moved on safely.
func passAt(t *testing.T, a *app.App, clock *apptest.Clock, at time.Time) {
	t.Helper()
	eventually(t, "the prune pass at "+at.Format(time.RFC3339), func() bool {
		return a.State().Prune.At.Equal(at) &&
			slices.ContainsFunc(clock.Alarms(), at.Add(app.PruneEvery).Equal)
	})
}

// send sends true to the wait ack of the run id.
func send(t *testing.T, a *app.App, id string) {
	t.Helper()
	if err := a.Send(id, "ack", json.RawMessage(`true`)); err != nil {
		t.Fatal(err)
	}
}

// runRecord is a finished run's saved form, as moon-kit/workflow writes it,
// for a run file a test puts in place before the app starts.
type runRecord struct {
	ID          string          `json:"id"`
	Workflow    string          `json:"workflow"`
	Parent      string          `json:"parent,omitempty"`
	Status      workflow.Status `json:"status"`
	Created     time.Time       `json:"created"`
	Updated     time.Time       `json:"updated"`
	HasChildren bool            `json:"has_children,omitempty"`
}

// writeRun writes rec as a run file of the workflow its id names.
func writeRun(t *testing.T, stateDir string, rec runRecord) {
	t.Helper()
	name, _, _ := strings.Cut(rec.ID, ".")
	rec.Workflow = name
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(stateDir, "runs", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, rec.ID+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// eventTime returns the time the events service at base stored the event
// id with, as the feed serves it.
func eventTime(t *testing.T, base, id string) time.Time {
	t.Helper()
	resp, err := http.Get(base + "/api/feed?limit=1000")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var page struct {
		Events []struct {
			ID   string    `json:"id"`
			Time time.Time `json:"time"`
		} `json:"events"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	for _, ev := range page.Events {
		if ev.ID == id {
			return ev.Time
		}
	}
	t.Fatalf("event %s is not in the feed", id)
	return time.Time{}
}
