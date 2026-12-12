package app_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/services/flows/internal/app/apptest"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

// TestStateShowsThePipeline: each row of State says what starts its
// workflow, what it emits, and which workflows those kinds start or wake.
// A workflow outside the pipeline has empty lists that encode as [].
func TestStateShowsThePipeline(t *testing.T) {
	build := flowDef("build", 1, sh("make", "true"))
	build.On, build.Emit, build.EmitFailed = []string{
		"demo.push",
	}, "demo.built", "demo.build-failed"
	test := flowDef("test", 1, sh("check", "true"))
	test.On, test.Emit = []string{"demo.built"}, "demo.tested"
	report := flowDef("report", 1, waitStep("result"), sh("say", "true"))
	report.On = []string{"demo.push"}
	report.Wakes = []config.Wake{
		{Kind: "demo.tested", Tag: "root", Wait: "result"},
		{Kind: "demo.build-failed", Tag: "root", Wait: "result"},
	}
	plain := flowDef("plain", 1, sh("one", "true"))
	a := newApp(t, config.Config{Workflows: []config.Workflow{build, test, report, plain}},
		t.TempDir(), apptest.NewClock(t0))

	got := map[string]app.WorkflowState{}
	for _, w := range a.State().Workflows {
		got[w.Name] = w
	}
	none := []string{}
	want := map[string]app.WorkflowState{
		"build": {
			StartsOn: app.StartsOn{Kinds: []string{"demo.push"}}, WakesOn: none,
			Emits: app.Emits{Completed: "demo.built", Failed: "demo.build-failed"},
			Consumers: []app.Consumer{
				{Kind: "demo.build-failed", Workflow: "report", Via: "wake"},
				{Kind: "demo.built", Workflow: "test", Via: "on"},
			},
		},
		"test": {
			StartsOn: app.StartsOn{Kinds: []string{"demo.built"}}, WakesOn: none,
			Emits:     app.Emits{Completed: "demo.tested"},
			Consumers: []app.Consumer{{Kind: "demo.tested", Workflow: "report", Via: "wake"}},
		},
		"report": {
			StartsOn:  app.StartsOn{Kinds: []string{"demo.push"}},
			WakesOn:   []string{"demo.build-failed", "demo.tested"},
			Consumers: []app.Consumer{},
		},
		"plain": {StartsOn: app.StartsOn{Kinds: none}, WakesOn: none, Consumers: []app.Consumer{}},
	}
	for name, w := range want {
		row := got[name]
		row.Name, row.Workers, row.Sandbox = "", 0, app.SandboxState{}
		if !reflect.DeepEqual(row, w) {
			t.Errorf("State row %s = %+v, want %+v", name, row, w)
		}
	}

	data, err := json.Marshal(got["plain"])
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		`"starts_on":{"kinds":[],"schedule":""}`, `"wakes_on":[]`,
		`"emits":{"completed":"","failed":""}`, `"consumers":[]`,
	} {
		if !strings.Contains(string(data), key) {
			t.Errorf("the row of plain encodes as %s, lacks %s", data, key)
		}
	}
}

// TestStateShowsTheSandbox: each row of State says whether its workflow's
// steps run fenced, with the default reach or a grant, or with the sandbox
// off, and lists what the grant adds. A list with nothing in it, and every
// list of a workflow that is off, encodes as [].
func TestStateShowsTheSandbox(t *testing.T) {
	launcherOnPath(t, 0o700)
	fetch := sandboxed("fetch", "{}\n", sh("get", "true"))
	fetch.Grant = config.Grant{
		Hosts:  []string{"api.example.com", "*.example.org"},
		Writes: []string{"/data/demo/out"},
	}
	cfg := config.Config{Workflows: []config.Workflow{
		sandboxed(
			"plain",
			"{}\n",
			sh("one", "true"),
		), fetch, sandboxOff("legacy", sh("old", "true")),
	}}
	a := newApp(t, cfg, t.TempDir(), apptest.NewClock(t0))

	got := map[string]app.SandboxState{}
	var legacy app.WorkflowState
	for _, w := range a.State().Workflows {
		got[w.Name] = w.Sandbox
		if w.Name == "legacy" {
			legacy = w
		}
	}
	none := []string{}
	want := map[string]app.SandboxState{
		"plain": {
			Mode:   app.SandboxDefault,
			Label:  "flows.plain",
			Hosts:  none,
			Reads:  none,
			Writes: none,
		},
		"fetch": {
			Mode: app.SandboxGranted, Label: "flows.fetch",
			Hosts: []string{"api.example.com", "*.example.org"}, Reads: none,
			Writes: []string{"/data/demo/out"},
		},
		"legacy": {Mode: app.SandboxOff, Hosts: none, Reads: none, Writes: none},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("State sandboxes = %+v, want %+v", got, want)
	}

	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if key := `"sandbox":{"mode":"off","label":"","hosts":[],"reads":[],"writes":[]}`; !strings.Contains(
		string(data),
		key,
	) {
		t.Errorf("the row of legacy encodes as %s, lacks %s", data, key)
	}
}
