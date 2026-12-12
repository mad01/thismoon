package server

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

// pageKeys are the JSON keys the page's script reads, by the object it
// reads them from. TestPageReadsKeysTheAPIServes checks each one in the
// answers of a running server, so a key the API renames or drops fails
// there, and TestPageNamesItsKeys checks the page still reads each one.
var pageKeys = map[string][]string{
	"state":   {"feed", "global", "workflows"},
	"feed":    {"error", "gap", "gap_at", "read_at", "skipped"},
	"skipped": {"bad_id", "too_old", "no_tag", "not_found", "finished", "exists"},
	"workflow": {
		"name", "workers", "pending", "running", "waiting", "held", "limit", "schedule",
		"starts_on", "wakes_on", "emits", "consumers", "sandbox",
	},
	"sandbox":   {"mode", "label", "hosts", "reads", "writes"},
	"limit":     {"tries", "per", "used", "resets_at"},
	"starts_on": {"kinds", "schedule"},
	"emits":     {"completed", "failed"},
	"consumer":  {"kind", "workflow", "via"},
	"schedule": {
		"spec", "overlap", "next", "last", "skipped", "blocked_by", "dropped",
		"dropped_since_start", "error",
	},
	"run":           {"id", "workflow", "status", "created", "updated"},
	"held run":      {"held", "wake_at"},
	"waiting run":   {"wait"},
	"failed run":    {"error"},
	"completed run": {"output"},
	"error answer":  {"error"},
}

func TestIndexPage(t *testing.T) {
	ts := start(t, config.Config{})
	resp, err := ts.client.Get(ts.url + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("GET / Content-Type = %q, want text/html; charset=utf-8", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
		t.Errorf(
			"GET / Cache-Control = %q, want no-cache, so a rebuild shows on the next load",
			got,
		)
	}
	page := string(indexHTML)
	for _, landmark := range []string{
		"<title>Flows</title>",
		`<script src="/webkit/boot.js">`,
		`<script src="/webkit/webkit.js">`,
		`id="workflows"`, `id="schedules"`, `id="look"`, `id="recent"`, `id="pipeline"`,
		`id="sandbox"`, `id="off-warning"`,
		"Schedules", "Needs a look", "Recent", "Pipeline", "Sandbox",
		"'/api/state'", "'/api/runs?status='",
	} {
		if !strings.Contains(page, landmark) {
			t.Errorf("the page lacks %q", landmark)
		}
	}
	// The page renders run data as text only: Webkit.el's html attribute
	// and innerHTML would read a step's output as markup.
	for _, unsafe := range []string{"innerHTML", "html:", "insertAdjacentHTML", "document.write"} {
		if strings.Contains(page, unsafe) {
			t.Errorf("the page uses %s; render run data as text", unsafe)
		}
	}
	// The webkit assets the page loads are served beside it.
	if code, _ := ts.do(t, http.MethodGet, "/webkit/webkit.css", nil); code != http.StatusOK {
		t.Errorf("GET /webkit/webkit.css = %d, want 200", code)
	}
}

// TestPageMakesNoExternalRequest: the page loads only what the service
// serves, so it works offline and sends nothing off the machine.
func TestPageMakesNoExternalRequest(t *testing.T) {
	page := string(indexHTML)
	for _, scheme := range []string{"http://", "https://"} {
		if strings.Contains(page, scheme) {
			t.Errorf("the page holds an external URL (%s)", scheme)
		}
	}
	for _, m := range regexp.MustCompile(`(?:src|href)="([^"]*)"`).FindAllStringSubmatch(page, -1) {
		if !strings.HasPrefix(m[1], "/") || strings.HasPrefix(m[1], "//") {
			t.Errorf("the page loads %q; use a path on this service", m[1])
		}
	}
}

// TestPageNamesItsKeys keeps pageKeys honest the other way: each key is
// one the page's script still reads, as .key or 'key'.
func TestPageNamesItsKeys(t *testing.T) {
	page := string(indexHTML)
	for where, keys := range pageKeys {
		for _, k := range keys {
			if !strings.Contains(page, "."+k) && !strings.Contains(page, "'"+k+"'") {
				t.Errorf("pageKeys[%q] holds %q, which the page does not read", where, k)
			}
		}
	}
}

// TestPageReadsKeysTheAPIServes builds a state with one workflow whose
// limit holds a run and has a failed run, and one with a waiting and a
// completed run, through the real app. It then reads the answers the page
// reads, with the page's own queries, and checks every key in pageKeys.
func TestPageReadsKeysTheAPIServes(t *testing.T) {
	limited := flowDef("limited", sh("boom", `echo "boom: bad input" >&2; exit 3`))
	limited.Limit = config.Limit{Tries: 1, Per: time.Hour}
	ts := start(t, config.Config{
		Limit:     config.Limit{Tries: 10, Per: time.Hour},
		Workflows: []config.Workflow{flowDef("demo", okStep, waitStep("ack")), limited},
	})
	ts.startRun(t, "limited", "f1")
	ts.waitRun(t, "limited.f1", hasStatus(workflow.StatusFailed))
	ts.startRun(t, "limited", "h1")
	ts.waitRun(t, "limited.h1", func(in workflow.Info) bool { return in.Held != "" })
	ts.startRun(t, "demo", "c1")
	ts.reached(t, "demo.c1", "ack")
	ts.want(t, http.StatusNoContent, http.MethodPost, "/api/runs/demo.c1/values",
		map[string]any{"name": "ack", "value": true}, nil)
	ts.waitRun(t, "demo.c1", hasStatus(workflow.StatusCompleted))
	ts.startRun(t, "demo", "w1")
	ts.reached(t, "demo.w1", "ack")

	var st map[string]any
	ts.want(t, http.StatusOK, http.MethodGet, "/api/state", nil, &st)
	hasKeys(t, "state", st)
	hasKeys(t, "skipped", object(t, object(t, st["feed"])["skipped"]))
	hasKeys(t, "limit", object(t, st["global"]))
	workflows, ok := st["workflows"].([]any)
	if !ok || len(workflows) != 2 {
		t.Fatalf("state workflows = %v, want demo and limited", st["workflows"])
	}
	for _, w := range workflows {
		row := object(t, w)
		hasKeys(t, "workflow", row)
		hasKeys(t, "starts_on", object(t, row["starts_on"]))
		hasKeys(t, "emits", object(t, row["emits"]))
		hasKeys(t, "sandbox", object(t, row["sandbox"]))
		if row["name"] == "limited" {
			hasKeys(t, "limit", object(t, row["limit"]))
		}
	}
	// The feed's times are left out until the feed is read or loses
	// events, which this server without an events service never does, a
	// schedule's times until the scheduler looks, and a consumer in a
	// config with no pipeline; the server encodes app.State, so its
	// encoding carries the keys.
	data, err := json.Marshal(app.State{
		Feed: app.FeedState{ReadAt: t0, Gap: true, GapAt: t0},
		Workflows: []app.WorkflowState{{
			Name:      "timed",
			Schedule:  &app.ScheduleState{Spec: "every 15m", Next: t0, Last: t0},
			Consumers: []app.Consumer{{Kind: "demo.built", Workflow: "next", Via: "on"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var full map[string]any
	if err := json.Unmarshal(data, &full); err != nil {
		t.Fatal(err)
	}
	hasKeys(t, "feed", object(t, full["feed"]))
	rows, ok := full["workflows"].([]any)
	if !ok || len(rows) != 1 {
		t.Fatalf("encoded workflows = %v, want the one with a schedule", full["workflows"])
	}
	hasKeys(t, "schedule", object(t, object(t, rows[0])["schedule"]))
	consumers, ok := object(t, rows[0])["consumers"].([]any)
	if !ok || len(consumers) != 1 {
		t.Fatalf("encoded consumers = %v, want one", object(t, rows[0])["consumers"])
	}
	hasKeys(t, "consumer", object(t, consumers[0]))

	byKind := map[workflow.Status]string{
		workflow.StatusWaiting:   "waiting run",
		workflow.StatusFailed:    "failed run",
		workflow.StatusCompleted: "completed run",
	}
	for status, kind := range byKind {
		var runs []map[string]any
		ts.want(
			t,
			http.StatusOK,
			http.MethodGet,
			"/api/runs?status="+string(status)+"&limit=201",
			nil,
			&runs,
		)
		if len(runs) == 0 {
			t.Fatalf("GET /api/runs?status=%s found no run", status)
		}
		for _, run := range runs {
			hasKeys(t, "run", run)
			want := kind
			if run["id"] == "limited.h1" {
				want = "held run"
			}
			hasKeys(t, want, run)
		}
	}
	ts.want(t, http.StatusOK, http.MethodGet, "/api/runs?status=cancelled&limit=201", nil, nil)

	var answer map[string]any
	ts.want(t, http.StatusNotFound, http.MethodGet, "/api/runs/demo.none", nil, &answer)
	hasKeys(t, "error answer", answer)
}

// hasKeys fails the test for each key of pageKeys[where] that obj lacks.
func hasKeys(t *testing.T, where string, obj map[string]any) {
	t.Helper()
	keys, ok := pageKeys[where]
	if !ok {
		t.Fatalf("pageKeys has no %q", where)
	}
	for _, k := range keys {
		if _, ok := obj[k]; !ok {
			t.Errorf("%s %v has no key %q, which the page reads", where, obj, k)
		}
	}
}

// object returns v as a JSON object, failing the test when it is not one.
func object(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%v is not a JSON object", v)
	}
	return m
}
