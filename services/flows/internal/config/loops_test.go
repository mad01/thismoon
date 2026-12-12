package config_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/flows/internal/cond"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

// afterCheck is a workflows file that declares workflow demo with a run
// step "check" and then a step "work" with the given lines.
func afterCheck(workLines string) string {
	return "[workflow.demo]\n" +
		"[[workflow.demo.step]]\nname = \"check\"\nrun = [\"true\"]\n" +
		"[[workflow.demo.step]]\nname = \"work\"\n" + workLines + "\n"
}

// TestLoadLoopsAndBranches: each accepted form of when, unless and until
// loads to the step's Gate and Repeat, with at_cap "fail" when the file
// leaves it out.
func TestLoadLoopsAndBranches(t *testing.T) {
	when := func(c cond.Cond) *cond.Gate { return &cond.Gate{Cond: c} }
	unless := func(c cond.Cond) *cond.Gate { return &cond.Gate{Cond: c, Unless: true} }
	runWork := func(gate *cond.Gate, repeat *config.Repeat) config.Step {
		s := defaultStep("work", lookPath(t, "true"))
		s.Gate, s.Repeat = gate, repeat
		return s
	}
	poll := func(until cond.Cond, every time.Duration, rounds int, atCap config.AtCap) *config.Repeat {
		return &config.Repeat{Until: until, Every: every, Rounds: rounds, AtCap: atCap}
	}
	done := cond.Cond{Field: "state", Equals: "done"}
	cases := []struct {
		name  string
		lines string // the lines of step "work"
		want  config.Step
	}{
		{"neither", `run = ["true"]`, runWork(nil, nil)},
		{
			"when on a step, equals a boolean",
			`run = ["true"]` + "\n" + `when = { step = "check", field = "ok", equals = true }`,
			runWork(when(cond.Cond{Step: "check", Field: "ok", Equals: true}), nil),
		},
		{
			"when with no equals",
			`run = ["true"]` + "\n" + `when = { step = "check", field = "data.ok" }`,
			runWork(when(cond.Cond{Step: "check", Field: "data.ok"}), nil),
		},
		{
			"when equals a string",
			`run = ["true"]` + "\n" + `when = { step = "check", field = "kind", equals = "a.done" }`,
			runWork(when(cond.Cond{Step: "check", Field: "kind", Equals: "a.done"}), nil),
		},
		{
			"when equals an integer",
			`run = ["true"]` + "\n" + `when = { step = "check", field = "n", equals = 3 }`,
			runWork(when(cond.Cond{Step: "check", Field: "n", Equals: int64(3)}), nil),
		},
		{
			"when equals a float",
			`run = ["true"]` + "\n" + `when = { step = "check", field = "n", equals = 1.5 }`,
			runWork(when(cond.Cond{Step: "check", Field: "n", Equals: 1.5}), nil),
		},
		{
			"when on the input",
			`run = ["true"]` + "\n" + `when = { input = "data.steps.check.ok", equals = true }`,
			runWork(when(cond.Cond{Input: true, Field: "data.steps.check.ok", Equals: true}), nil),
		},
		{
			"unless on a step",
			`run = ["true"]` + "\n" + `unless = { step = "check", field = "timed_out" }`,
			runWork(unless(cond.Cond{Step: "check", Field: "timed_out"}), nil),
		},
		{
			"unless on the input",
			`run = ["true"]` + "\n" + `unless = { input = "data.steps.poll.ok", equals = true }`,
			runWork(unless(cond.Cond{Input: true, Field: "data.steps.poll.ok", Equals: true}), nil),
		},
		{
			"when on a wait step",
			`wait = "1h"` + "\n" + `when = { step = "check", field = "ok" }`,
			config.Step{
				Name: "work", Kind: config.StepWait, Wait: time.Hour,
				Gate: when(cond.Cond{Step: "check", Field: "ok"}),
			},
		},
		{
			"until, at_cap left out",
			`run = ["true"]` + "\n" +
				`until = { field = "state", equals = "done" }` + "\nevery = \"1m\"\nrounds = 30",
			runWork(nil, poll(done, time.Minute, 30, config.AtCapFail)),
		},
		{
			"until, at_cap continue",
			`run = ["true"]` + "\n" + `until = { field = "state", equals = "done" }` +
				"\nevery = \"1m\"\nrounds = 30\nat_cap = \"continue\"",
			runWork(nil, poll(done, time.Minute, 30, config.AtCapContinue)),
		},
		{
			"until, at_cap fail",
			`run = ["true"]` + "\n" + `until = { field = "state", equals = "done" }` +
				"\nevery = \"2h\"\nrounds = 1\nat_cap = \"fail\"",
			runWork(nil, poll(done, 2*time.Hour, 1, config.AtCapFail)),
		},
		{
			"until with no equals, shortest pause, most rounds",
			`run = ["true"]` + "\n" + `until = { field = "ready" }` +
				"\nevery = \"1s\"\nrounds = 1000",
			runWork(nil, poll(cond.Cond{Field: "ready"}, time.Second, config.MaxRounds,
				config.AtCapFail)),
		},
		{
			"until and when on one step",
			`run = ["true"]` + "\n" + `until = { field = "state", equals = "done" }` +
				"\nevery = \"1m\"\nrounds = 5\n" + `when = { step = "check", field = "ok" }`,
			runWork(when(cond.Cond{Step: "check", Field: "ok"}),
				poll(done, time.Minute, 5, config.AtCapFail)),
		},
		{
			"until in table form",
			"run = [\"true\"]\nevery = \"1m\"\nrounds = 2\n" +
				"[workflow.demo.step.until]\nfield = \"state\"\nequals = \"done\"",
			runWork(nil, poll(done, time.Minute, 2, config.AtCapFail)),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeConfig(t, "", map[string]string{"demo.toml": afterCheck(tc.lines)})
			got, err := config.Load(dirsOf(dir))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if s := got.Workflows[0].Steps[1]; !reflect.DeepEqual(s, tc.want) {
				t.Errorf("step work =\n%#v\nwant\n%#v", s, tc.want)
			}
		})
	}
}

// TestLoadRefusesLoopsAndBranches: each refusal names the file, the
// workflow, the step and the key.
func TestLoadRefusesLoopsAndBranches(t *testing.T) {
	const run = `run = ["true"]` + "\n"
	const repeat = "\nevery = \"1m\"\nrounds = 3"
	cases := []struct {
		name  string
		lines string // the lines of step "work"
		want  string // after `step "work": `
	}{
		{
			"when and unless",
			run + `when = { step = "check", field = "ok" }` + "\n" +
				`unless = { step = "check", field = "ok" }`,
			"has both when and unless; a step has at most one",
		},
		{
			"input and field",
			run + `when = { input = "data.ok", field = "ok" }`,
			"when: has both input and field",
		},
		{
			"step and input",
			run + `unless = { step = "check", input = "data.ok" }`,
			"unless: reads an earlier step or the input, not both",
		},
		{
			"neither step nor input",
			run + `when = { field = "ok" }`,
			"when: needs step, an earlier step, or input",
		},
		{
			"a step that is not earlier",
			run + `when = { step = "later", field = "ok" }`,
			`when: step "later" is not an earlier step`,
		},
		{
			"the step itself",
			run + `when = { step = "work", field = "ok" }`,
			`when: step "work" is not an earlier step`,
		},
		{
			"no field",
			run + `when = { step = "check" }`,
			`when: field needs a path`,
		},
		{
			"an empty key in the field",
			run + `when = { step = "check", field = "a..b" }`,
			`when: field "a..b" has an empty key`,
		},
		{
			"an array index",
			run + `when = { step = "check", field = "items[0].ok" }`,
			`when: field "items[0].ok" has an array index`,
		},
		{"an empty input", run + `unless = { input = "" }`, "unless: input needs a path"},
		{
			"equals an array",
			run + `when = { step = "check", field = "ok", equals = [1] }`,
			"when: equals must be a string, integer, float or boolean, got an array",
		},
		{
			"equals a table",
			run + `when = { step = "check", field = "ok", equals = { a = 1 } }`,
			"when: equals must be a string, integer, float or boolean, got a table",
		},
		{
			"equals a date",
			run + `when = { step = "check", field = "ok", equals = 2026-12-12 }`,
			"when: equals must be a string, integer, float or boolean",
		},
		{
			"equals nan",
			run + `when = { step = "check", field = "ok", equals = nan }`,
			"when: equals must be a finite number",
		},
		{
			"until on a wait step",
			`wait = "1h"` + "\n" + `until = { field = "state" }` + repeat,
			"until, every, rounds and at_cap belong to a run step; a wait step does not repeat",
		},
		{
			"every on a wait step",
			`wait = "1h"` + "\nevery = \"1m\"",
			"until, every, rounds and at_cap belong to a run step",
		},
		{
			"until without every",
			run + `until = { field = "state" }` + "\nrounds = 3",
			"until needs every",
		},
		{
			"until without rounds",
			run + `until = { field = "state" }` + "\nevery = \"1m\"",
			"until needs rounds",
		},
		{
			"every without until",
			run + "every = \"1m\"",
			"every, rounds and at_cap belong to a step with until",
		},
		{
			"rounds without until",
			run + "rounds = 3",
			"every, rounds and at_cap belong to a step with until",
		},
		{
			"at_cap without until",
			run + `at_cap = "continue"`,
			"every, rounds and at_cap belong to a step with until",
		},
		{
			"every zero",
			run + `until = { field = "state" }` + "\nevery = \"0s\"\nrounds = 3",
			"every: must be a positive span",
		},
		{
			"every negative",
			run + `until = { field = "state" }` + "\nevery = \"-1m\"\nrounds = 3",
			"every: must be a positive span",
		},
		{
			"every not a span",
			run + `until = { field = "state" }` + "\nevery = \"often\"\nrounds = 3",
			`every: must be a positive span such as 90m, 24h or 7d, got "often"`,
		},
		{
			"rounds zero",
			run + `until = { field = "state" }` + "\nevery = \"1m\"\nrounds = 0",
			"rounds must be 1 to 1000, got 0",
		},
		{
			"rounds past the cap",
			run + `until = { field = "state" }` + "\nevery = \"1m\"\nrounds = 1001",
			"rounds must be 1 to 1000, got 1001",
		},
		{
			"at_cap unknown",
			run + `until = { field = "state" }` + repeat + "\nat_cap = \"skip\"",
			`at_cap must be "fail" or "continue", got "skip"`,
		},
		{
			"until on a step",
			run + `until = { step = "check", field = "state" }` + repeat,
			"until: takes no step or input; it reads the step's own result",
		},
		{
			"until on the input",
			run + `until = { input = "data.state" }` + repeat,
			"until: takes no step or input",
		},
		{
			"until with no field",
			run + `until = { equals = "done" }` + repeat,
			"until: field needs a path",
		},
		{
			"until equals an array",
			run + `until = { field = "state", equals = ["done"] }` + repeat,
			"until: equals must be a string, integer, float or boolean, got an array",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeConfig(t, "", map[string]string{"bad.toml": afterCheck(tc.lines)})
			got, err := config.Load(dirsOf(dir))
			if err == nil {
				t.Fatalf("Load = %+v, nil, want an error", got)
			}
			want := `bad.toml: workflow "demo": step "work": ` + tc.want
			if !strings.Contains(err.Error(), want) {
				t.Errorf("Load error %q does not name %q", err, want)
			}
		})
	}
}

// TestLoadRefusesUnknownConditionKeys: a key the when, unless or until
// table does not know is an unknown key, like any other.
func TestLoadRefusesUnknownConditionKeys(t *testing.T) {
	cases := []struct{ lines, key string }{
		{`run = ["true"]` + "\n" + `when = { step = "check", feild = "ok" }`, "when.feild"},
		{`run = ["true"]` + "\n" + `unless = { input = "x", is = true }`, "unless.is"},
		{
			`run = ["true"]` + "\n" + `until = { field = "state", step = "check", eq = 1 }` +
				"\nevery = \"1m\"\nrounds = 3",
			"until.eq",
		},
	}
	for _, tc := range cases {
		dir := writeConfig(t, "", map[string]string{"bad.toml": afterCheck(tc.lines)})
		_, err := config.Load(dirsOf(dir))
		want := `unknown key "workflow.demo.step.` + tc.key + `"`
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Load of %q = %v, want an error naming %s", tc.lines, err, want)
		}
	}
}

// TestLoadRefusesConditionNotATable: when, unless and until are tables.
func TestLoadRefusesConditionNotATable(t *testing.T) {
	for _, key := range []string{"when", "unless", "until"} {
		lines := `run = ["true"]` + "\n" + key + ` = "check.ok"`
		dir := writeConfig(t, "", map[string]string{"bad.toml": afterCheck(lines)})
		if _, err := config.Load(dirsOf(dir)); err == nil ||
			!strings.Contains(err.Error(), "bad.toml") {
			t.Errorf("Load with %s as a string = %v, want an error naming bad.toml", key, err)
		}
	}
}
