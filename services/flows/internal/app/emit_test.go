package app_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/events/eventstest"
	"github.com/mad01/thismoon/services/flows/internal/app/apptest"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

// failStep is a run step that fails for good on its first try. It appends
// a line to the file $1 on each try, when given one.
var failStep = sh("check", `[ -n "$1" ] && echo x >> "$1"; echo boom >&2; exit 3`)

// failing is workflow name with emit and emit_failed set, whose step okStep
// completes and whose next step fails for good, counting its tries in the
// file count when count is not empty.
func failing(name, count string) config.Workflow {
	check := failStep
	if count != "" {
		check.Run = append(append([]string{}, check.Run...), count)
	}
	def := flowDef(name, 1, okStep, check)
	def.Emit, def.EmitFailed = name+".done", name+".failed"
	return def
}

// emitted is an event as the feed serves it, with its level and title.
type emitted struct {
	feedEvent
	Level string `json:"level"`
	Title string `json:"title"`
}

// emittedOf returns the events of kind the events service at base holds.
func emittedOf(t *testing.T, base, kind string) []emitted {
	t.Helper()
	resp, err := http.Get(base + "/api/feed?limit=1000")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var page struct {
		Events []emitted `json:"events"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	var out []emitted
	for _, ev := range page.Events {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

// TestFailedStepEmitsOnce: a step that fails for good sends one event of
// the emit_failed kind, at level error, with the run's tags and root, the
// results of the steps before it, the error and the failed step; then the
// run fails with the step's error, and no completed event goes out.
func TestFailedStepEmitsOnce(t *testing.T) {
	events := eventstest.Start(t)
	a := newApp(t, eventsConfig(events, failing("demo", "")), t.TempDir(),
		apptest.NewClock(time.Now()))
	run(t, a)

	in := runWhen(t, a, start(t, a, "demo", "k1"), hasStatus(workflow.StatusFailed))
	if !strings.Contains(in.Error, `step "check" failed`) || strings.Contains(in.Error, "_emit") {
		t.Errorf("run error %q, want the step's error alone", in.Error)
	}
	failed := emittedOf(t, events, "demo.failed")
	if len(failed) != 1 {
		t.Fatalf("demo.failed events = %+v, want 1", failed)
	}
	ev := failed[0]
	if ev.Source != "flows" || ev.Key != "demo.k1" || ev.Level != "error" ||
		ev.Title != "demo.k1 failed" || ev.Tags["workflow"] != "demo" ||
		ev.Tags["run"] != "demo.k1" || ev.Tags["root"] != "k1" {
		t.Errorf("demo.failed = %+v, want source flows, key demo.k1, level error, "+
			"title \"demo.k1 failed\", tags workflow demo, run demo.k1, root k1", ev)
	}
	var data struct {
		Run        string                     `json:"run"`
		Workflow   string                     `json:"workflow"`
		Steps      map[string]json.RawMessage `json:"steps"`
		Error      string                     `json:"error"`
		FailedStep string                     `json:"failed_step"`
		Input      json.RawMessage            `json:"input"`
	}
	if err := json.Unmarshal(ev.Data, &data); err != nil {
		t.Fatal(err)
	}
	if data.Run != "demo.k1" || data.Workflow != "demo" || data.FailedStep != "check" ||
		!strings.Contains(data.Error, "exit code 3") || !strings.Contains(data.Error, "boom") ||
		len(data.Steps) != 1 || !sameJSON(t, data.Steps["work"], json.RawMessage(`{"ok":true}`)) ||
		data.Input != nil {
		t.Errorf("demo.failed data = %s, want the run, its workflow, the work step's result, "+
			"the error and failed_step check, no input", ev.Data)
	}
	if done := emittedOf(t, events, "demo.done"); len(done) != 0 {
		t.Errorf("demo.done events = %+v, want none from a failed run", done)
	}
}

// TestFailedRunEmitsNothingElse: a run that is cancelled, one whose steps
// changed, and one whose failed try a retry makes good send no event of the
// emit_failed kind.
func TestFailedRunEmitsNothingElse(t *testing.T) {
	t.Run("cancel", func(t *testing.T) {
		events := eventstest.Start(t)
		release := filepath.Join(t.TempDir(), "release")
		gated := failing("demo", "")
		gated.Steps = []config.Step{
			sh("gate", `while [ ! -e "$1" ]; do sleep 0.002; done`, release),
			waitStep("ack"),
		}
		a := newApp(t, eventsConfig(events, gated), t.TempDir(), apptest.NewClock(time.Now()))
		run(t, a)

		running := start(t, a, "demo", "k1")
		runWhen(t, a, running, hasStatus(workflow.StatusRunning))
		if err := a.Cancel(running, "stop"); err != nil {
			t.Fatal(err)
		}
		runWhen(t, a, running, hasStatus(workflow.StatusCancelled))
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		waiting := start(t, a, "demo", "k2")
		runWhen(t, a, waiting, waitingAt("ack"))
		if err := a.Cancel(waiting, "stop"); err != nil {
			t.Fatal(err)
		}
		runWhen(t, a, waiting, hasStatus(workflow.StatusCancelled))
		if failed := emittedOf(t, events, "demo.failed"); len(failed) != 0 {
			t.Errorf("demo.failed events = %+v, want none from cancelled runs", failed)
		}
	})
	t.Run("steps changed", func(t *testing.T) {
		events := eventstest.Start(t)
		stateDir, clock := t.TempDir(), apptest.NewClock(time.Now())
		before := failing("demo", "")
		before.Steps = []config.Step{waitStep("ack")}
		first := newApp(t, eventsConfig(events, before), stateDir, clock)
		stop := run(t, first)
		id := start(t, first, "demo", "k1")
		runWhen(t, first, id, waitingAt("ack"))
		stop()

		after := failing("demo", "")
		after.Steps = []config.Step{okStep, waitStep("ack")}
		second := newApp(t, eventsConfig(events, after), stateDir, clock)
		run(t, second)
		if err := second.Send(id, "ack", json.RawMessage(`true`)); err != nil {
			t.Fatal(err)
		}
		in := runWhen(t, second, id, hasStatus(workflow.StatusFailed))
		if !strings.Contains(in.Error, "changed since this run started") {
			t.Fatalf("run error %q, want the steps change", in.Error)
		}
		if failed := emittedOf(t, events, "demo.failed"); len(failed) != 0 {
			t.Errorf("demo.failed events = %+v, want none on a steps change", failed)
		}
	})
	t.Run("retry makes good", func(t *testing.T) {
		events := eventstest.Start(t)
		retried := failing("demo", "")
		step := sh("check", `if [ "$FLOWS_TRY" = 1 ]; then exit 1; fi; echo 2`)
		step.Tries, step.Backoff = 2, []time.Duration{time.Minute}
		retried.Steps = []config.Step{step}
		clock := apptest.NewClock(time.Now())
		a := newApp(t, eventsConfig(events, retried), t.TempDir(), clock)
		run(t, a)

		id := start(t, a, "demo", "k1")
		in := runWhen(t, a, id, hasStatus(workflow.StatusWaiting))
		clock.Add(in.WakeAt.Sub(clock.Now()))
		runWhen(t, a, id, hasStatus(workflow.StatusCompleted))
		if failed := emittedOf(t, events, "demo.failed"); len(failed) != 0 {
			t.Errorf("demo.failed events = %+v, want none after a retry made good", failed)
		}
		if done := emittedOf(t, events, "demo.done"); len(done) != 1 {
			t.Errorf("demo.done events = %d, want 1", len(done))
		}
	})
}

// TestFailedEmitSurvivesARestart: with events down, a run whose step
// failed for good waits for its emit's next try; a new app on the same
// state directory sends the event once events is up, runs no step again,
// and fails the run.
func TestFailedEmitSurvivesARestart(t *testing.T) {
	events := eventstest.Start(t)
	sw := newSwitch(t, events)
	stateDir, clock := t.TempDir(), apptest.NewClock(time.Now())
	count := filepath.Join(t.TempDir(), "count")
	cfg := eventsConfig(sw.url, failing("demo", count))

	first := newApp(t, cfg, stateDir, clock)
	stop := run(t, first)
	id := start(t, first, "demo", "k1")
	in := runWhen(t, first, id, func(in workflow.Info) bool { return !in.WakeAt.IsZero() })
	if in.Status != workflow.StatusWaiting {
		t.Fatalf("with events down: %s is %s, want waiting for the emit's next try", id, in.Status)
	}
	stop()

	sw.set(modeUp)
	second := newApp(t, cfg, stateDir, clock)
	run(t, second)
	clock.Add(in.WakeAt.Sub(clock.Now()))
	after := runWhen(t, second, id, hasStatus(workflow.StatusFailed))
	if !strings.Contains(after.Error, `step "check" failed`) {
		t.Errorf("run error %q, want the step's error", after.Error)
	}
	if failed := emittedOf(t, events, "demo.failed"); len(failed) != 1 ||
		failed[0].Key != "demo.k1" {
		t.Errorf("demo.failed events = %+v, want one keyed demo.k1", failed)
	}
	if n := lineCount(t, count); n != 1 {
		t.Errorf("the failed step ran %d times, want 1", n)
	}
}

// TestFailedEmitRefusalIsFinal: a failed run's event that events refuses
// with a 4xx is tried once, and the run fails with both errors.
func TestFailedEmitRefusalIsFinal(t *testing.T) {
	events, posts := refusingEvents(t, eventstest.Start(t), http.StatusBadRequest)
	a := newApp(t, eventsConfig(events, failing("demo", "")), t.TempDir(),
		apptest.NewClock(time.Now()))
	run(t, a)

	in := runWhen(t, a, start(t, a, "demo", "k1"), hasStatus(workflow.StatusFailed))
	for _, want := range []string{`step "check" failed`, "events service returned 400"} {
		if !strings.Contains(in.Error, want) {
			t.Errorf("run error %q does not hold %q", in.Error, want)
		}
	}
	if n := posts.Load(); n != 1 {
		t.Errorf("emit tries = %d, want 1", n)
	}
}

// TestRootPassesDownAChain: the first run of a chain is its own root, by
// its key, unless the event that started it has a root tag; each run an
// emitted event starts passes that root on, to its completed and its
// failed event alike.
func TestRootPassesDownAChain(t *testing.T) {
	events := eventstest.Start(t)
	first := onEvents("first", []string{"demo.hello"}, okStep)
	first.Emit = "first.done"
	second := onEvents("second", []string{"first.done"}, okStep)
	second.Emit = "second.done"
	third := failing("third", "")
	third.On = []string{"second.done"}
	a := newApp(t, eventsConfig(events, first, second, third), t.TempDir(),
		apptest.NewClock(time.Now()))
	run(t, a)
	following(t, a)

	post(t, events, demoEvent("demo.hello", "k1"))
	post(t, events, tagged(demoEvent("demo.hello", "k2"), "root", "r9"))
	start(t, a, "first", "k3")
	for key, root := range map[string]string{"k1": "k1", "k2": "r9", "k3": "k3"} {
		runWhen(t, a, "third.second.first."+key, hasStatus(workflow.StatusFailed))
		for kind, id := range map[string]string{
			"first.done":   "first." + key,
			"second.done":  "second.first." + key,
			"third.failed": "third.second.first." + key,
		} {
			eventually(
				t,
				kind+" of "+id,
				func() bool { return emittedBy(t, events, kind, id) != nil },
			)
			if got := emittedBy(t, events, kind, id).Tags["root"]; got != root {
				t.Errorf("%s of %s: root %q, want %q", kind, id, got, root)
			}
		}
	}
}

// emittedBy returns the event of kind that the run id sent, or nil.
func emittedBy(t *testing.T, base, kind, id string) *emitted {
	t.Helper()
	for _, ev := range emittedOf(t, base, kind) {
		if ev.Key == id {
			return &ev
		}
	}
	return nil
}

// TestJoinWaitsForBothUpstreams: two workflows and a join start on one
// event; the join waits for each upstream's event by the root tag, and
// completes only once both came, in either order. A wait's time limit
// covers an upstream that never answers.
func TestJoinWaitsForBothUpstreams(t *testing.T) {
	for _, tc := range []struct {
		name    string
		first   string // the upstream released first
		second  string // released after the join is seen waiting; empty: never
		timeout bool   // the join's waits have a time limit
	}{
		{"a first", "a", "b", false},
		{"b first", "b", "a", false},
		{"b never answers", "a", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := eventstest.Start(t)
			dir := t.TempDir()
			gated := func(name string) config.Workflow {
				def := onEvents(name, []string{"go.now"},
					sh("work", `while [ ! -e "$1" ]; do sleep 0.002; done; cat >/dev/null; echo 1`,
						filepath.Join(dir, name)))
				def.Emit = name + ".done"
				return def
			}
			limit := time.Duration(0)
			if tc.timeout {
				limit = time.Hour
			}
			join := onEvents("join", []string{"go.now"},
				config.Step{Name: "a", Kind: config.StepWait, Wait: limit},
				config.Step{Name: "b", Kind: config.StepWait, Wait: limit})
			join.Wakes = []config.Wake{
				{Kind: "a.done", Tag: "root", Wait: "a"},
				{Kind: "b.done", Tag: "root", Wait: "b"},
			}
			clock := apptest.NewClock(time.Now())
			svc := newApp(t, eventsConfig(events, gated("a"), gated("b"), join), t.TempDir(), clock)
			run(t, svc)
			following(t, svc)

			post(t, events, demoEvent("go.now", "k1"))
			runWhen(t, svc, "join.k1", waitingAt("a"))
			release(t, dir, tc.first)
			upstream := tc.first + ".done"
			eventually(t, upstream, func() bool { return len(emittedOf(t, events, upstream)) == 1 })
			handled(t, svc, emittedOf(t, events, upstream)[0].ID)
			// The join's waits are named for the upstreams: with one answered,
			// it waits at the other.
			other := map[string]string{"a": "b", "b": "a"}[tc.first]
			runWhen(t, svc, "join.k1", waitingAt(other))

			if tc.second != "" {
				release(t, dir, tc.second)
			} else {
				clock.Add(limit)
			}
			in := runWhen(t, svc, "join.k1", hasStatus(workflow.StatusCompleted))
			var out struct {
				Steps map[string]struct {
					Kind     string `json:"kind"`
					TimedOut bool   `json:"timed_out"`
				} `json:"steps"`
			}
			if err := json.Unmarshal(in.Output, &out); err != nil {
				t.Fatal(err)
			}
			if got := out.Steps["a"]; got.Kind != "a.done" {
				t.Errorf("join's wait a = %+v, want the a.done event", got)
			}
			wantB := struct {
				Kind     string `json:"kind"`
				TimedOut bool   `json:"timed_out"`
			}{Kind: "b.done"}
			if tc.timeout {
				wantB.Kind, wantB.TimedOut = "", true
			}
			if got := out.Steps["b"]; got != wantB {
				t.Errorf("join's wait b = %+v, want %+v", got, wantB)
			}
			if runs := runsOf(t, svc, "join"); len(runs) != 1 {
				t.Errorf("join runs = %v, want the one run join.k1", ids(runs))
			}
		})
	}
}

// release lets the gated step of workflow name in dir finish.
func release(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// lineCount counts the lines in the file at path; a missing file has none.
func lineCount(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}
