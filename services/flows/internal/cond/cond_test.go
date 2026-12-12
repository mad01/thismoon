package cond_test

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/flows/internal/cond"
	"github.com/mad01/thismoon/services/flows/internal/flow"
)

func TestCondHolds(t *testing.T) {
	tests := []struct {
		name   string
		doc    string
		field  string
		equals any
		want   bool
	}{
		// The path.
		{"top key equals", `{"state":"done"}`, "state", "done", true},
		{
			"nested key equals",
			`{"data":{"steps":{"check":{"ok":true}}}}`,
			"data.steps.check.ok",
			true,
			true,
		},
		{"missing key", `{"state":"done"}`, "status", "done", false},
		{"missing key, no equals", `{"state":"done"}`, "status", nil, false},
		{"missing key on the way", `{"data":{}}`, "data.steps.ok", nil, false},
		{"string on the way", `{"data":"x"}`, "data.ok", nil, false},
		{"null on the way", `{"data":null}`, "data.ok", nil, false},
		{"array on the way", `{"items":[{"ok":true}]}`, "items.0.ok", nil, false},
		{"key with digits on an object", `{"items":{"0":{"ok":true}}}`, "items.0.ok", true, true},
		{"padded JSON", " {\"ok\": true}\n", "ok", nil, true},

		// The document is not a JSON object.
		{"array document", `[{"ok":true}]`, "ok", nil, false},
		{"string document", `"done"`, "state", nil, false},
		{"number document", `1`, "state", nil, false},
		{"null document", `null`, "state", nil, false},
		{"bool document", `true`, "state", nil, false},
		{"not JSON", `state: done`, "state", nil, false},
		{"empty document", ``, "state", nil, false},
		{"trailing text", `{"ok":true} more`, "ok", nil, false},

		// No equals: present, and neither null nor false.
		{"true is there", `{"a":true}`, "a", nil, true},
		{"false is not", `{"a":false}`, "a", nil, false},
		{"null is not", `{"a":null}`, "a", nil, false},
		{"zero is there", `{"a":0}`, "a", nil, true},
		{"empty string is there", `{"a":""}`, "a", nil, true},
		{"empty array is there", `{"a":[]}`, "a", nil, true},
		{"empty object is there", `{"a":{}}`, "a", nil, true},
		{"string false is there", `{"a":"false"}`, "a", nil, true},

		// Strings and bools.
		{"string differs", `{"a":"running"}`, "a", "done", false},
		{"string case differs", `{"a":"Done"}`, "a", "done", false},
		{"string after unescape", `{"a":"done"}`, "a", "done", true},
		{"empty string equals empty", `{"a":""}`, "a", "", true},
		{"bool equals false", `{"a":false}`, "a", false, true},
		{"bool differs", `{"a":false}`, "a", true, false},

		// Null, objects and arrays equal nothing.
		{"null is not false", `{"a":null}`, "a", false, false},
		{"null is not a string", `{"a":null}`, "a", "null", false},
		{"null is not zero", `{"a":null}`, "a", int64(0), false},
		{"object is not a string", `{"a":{}}`, "a", "", false},
		{"array is not a number", `{"a":[1]}`, "a", int64(1), false},

		// No conversion between types.
		{"string is not a number", `{"a":"1"}`, "a", int64(1), false},
		{"number is not a string", `{"a":1}`, "a", "1", false},
		{"string is not a bool", `{"a":"true"}`, "a", true, false},
		{"bool is not a string", `{"a":true}`, "a", "true", false},
		{"zero is not false", `{"a":0}`, "a", false, false},
		{"one is not true", `{"a":1}`, "a", true, false},

		// Numbers by value.
		{"int equals int", `{"a":200}`, "a", int64(200), true},
		{"int differs", `{"a":201}`, "a", int64(200), false},
		{"negative int", `{"a":-3}`, "a", int64(-3), true},
		{"minus zero is zero", `{"a":-0}`, "a", int64(0), true},
		{"fraction form equals int", `{"a":1.0}`, "a", int64(1), true},
		{"exponent form equals int", `{"a":1e3}`, "a", int64(1000), true},
		{"fraction is not int", `{"a":1.5}`, "a", int64(1), false},
		{"float equals float", `{"a":1.5}`, "a", 1.5, true},
		{"whole number equals float", `{"a":2}`, "a", 2.0, true},
		{"float differs", `{"a":1.25}`, "a", 1.5, false},
		{"int exact past 2^53", `{"a":9007199254740993}`, "a", int64(9007199254740993), true},
		{
			"int exact past 2^53, differs",
			`{"a":9007199254740993}`,
			"a",
			int64(9007199254740992),
			false,
		},
		{"whole number past int64", `{"a":9223372036854775808}`, "a", int64(math.MaxInt64), false},
		{"number past float64", `{"a":1e400}`, "a", math.MaxFloat64, false},
		{"type a load refuses", `{"a":1}`, "a", 1, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := cond.Cond{Step: "check", Field: tt.field, Equals: tt.equals}
			if got := c.Holds(json.RawMessage(tt.doc)); got != tt.want {
				t.Errorf("Holds(%s) on %q equals %#v = %v, want %v",
					tt.doc, tt.field, tt.equals, got, tt.want)
			}
		})
	}
}

func TestCondHoldsNilDocument(t *testing.T) {
	c := cond.Cond{Step: "check", Field: "ok"}
	if c.Holds(nil) {
		t.Error("Holds(nil) = true, want false: a step with no result holds nothing")
	}
}

func TestGateRuns(t *testing.T) {
	okTrue := cond.Cond{Step: "poll", Field: "ok", Equals: true}
	tests := []struct {
		name string
		gate cond.Gate
		doc  string
		want bool
	}{
		{"when holds", cond.Gate{Cond: okTrue}, `{"ok":true}`, true},
		{"when does not hold", cond.Gate{Cond: okTrue}, `{"ok":false}`, false},
		{"unless holds", cond.Gate{Cond: okTrue, Unless: true}, `{"ok":true}`, false},
		{"unless does not hold", cond.Gate{Cond: okTrue, Unless: true}, `{"ok":false}`, true},
		// A skipped step's result has no field but "skipped": a when on it
		// skips too, an unless lets the step run.
		{"when on a skipped step", cond.Gate{Cond: okTrue}, `{"skipped":true}`, false},
		{
			"unless on a skipped step",
			cond.Gate{Cond: okTrue, Unless: true},
			`{"skipped":true}`,
			true,
		},
		{
			"unless a wait timed out",
			cond.Gate{Cond: cond.Cond{Step: "b", Field: "timed_out"}, Unless: true},
			flow.WaitTimedOut, false,
		},
		{
			"when a wait's event has a kind",
			cond.Gate{Cond: cond.Cond{Step: "a", Field: "kind", Equals: "a.done"}},
			`{"kind":"a.done","data":{"steps":{"check":{"ok":true}}}}`, true,
		},
		{
			"input of an upstream run",
			cond.Gate{
				Cond:   cond.Cond{Input: true, Field: "data.steps.poll.ok", Equals: true},
				Unless: true,
			},
			`{"kind":"demo.done","data":{"steps":{"poll":{"state":"done","ok":true}}}}`, false,
		},
		{
			"input without the field",
			cond.Gate{
				Cond:   cond.Cond{Input: true, Field: "data.steps.poll.ok", Equals: true},
				Unless: true,
			},
			`{"kind":"demo.done","data":{"steps":{"poll":{"state":"running"}}}}`, true,
		},
		{"when on a result that is not JSON", cond.Gate{Cond: okTrue}, `"ok"`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.gate.Runs(json.RawMessage(tt.doc)); got != tt.want {
				t.Errorf("Runs(%s) = %v, want %v", tt.doc, got, tt.want)
			}
		})
	}
}

func TestGateCheck(t *testing.T) {
	earlier := []string{"start", "poll"}
	tests := []struct {
		name string
		gate cond.Gate
		want []string // a part of each error, in order
	}{
		{
			"step and field",
			cond.Gate{Cond: cond.Cond{Step: "poll", Field: "ok", Equals: true}},
			nil,
		},
		{
			"input",
			cond.Gate{Cond: cond.Cond{Input: true, Field: "data.steps.poll.ok"}, Unless: true},
			nil,
		},
		{
			"string equals",
			cond.Gate{Cond: cond.Cond{Step: "start", Field: "job", Equals: "j-17"}},
			nil,
		},
		{
			"int equals",
			cond.Gate{Cond: cond.Cond{Step: "start", Field: "n", Equals: int64(3)}},
			nil,
		},
		{"float equals", cond.Gate{Cond: cond.Cond{Step: "start", Field: "n", Equals: 0.5}}, nil},
		{
			"a later or unknown step",
			cond.Gate{Cond: cond.Cond{Step: "fetch", Field: "ok"}},
			[]string{`when: step "fetch" is not an earlier step`},
		},
		{
			"named in an unless",
			cond.Gate{Cond: cond.Cond{Step: "fetch", Field: "ok"}, Unless: true},
			[]string{`unless: step "fetch" is not an earlier step`},
		},
		{
			"both step and input",
			cond.Gate{Cond: cond.Cond{Step: "poll", Input: true, Field: "ok"}},
			[]string{"when: reads an earlier step or the input, not both"},
		},
		{
			"neither step nor input",
			cond.Gate{Cond: cond.Cond{Field: "ok"}},
			[]string{"when: needs step, an earlier step, or input"},
		},
		{
			"no field",
			cond.Gate{Cond: cond.Cond{Step: "poll"}},
			[]string{"when: field needs a path"},
		},
		{
			"no input path",
			cond.Gate{Cond: cond.Cond{Input: true}},
			[]string{"when: input needs a path"},
		},
		{
			"empty key in the middle",
			cond.Gate{Cond: cond.Cond{Step: "poll", Field: "data..ok"}},
			[]string{`when: field "data..ok" has an empty key`},
		},
		{
			"leading dot",
			cond.Gate{Cond: cond.Cond{Input: true, Field: ".data"}},
			[]string{`when: input ".data" has an empty key`},
		},
		{
			"trailing dot",
			cond.Gate{Cond: cond.Cond{Step: "poll", Field: "data."}},
			[]string{`when: field "data." has an empty key`},
		},
		{
			"array index",
			cond.Gate{Cond: cond.Cond{Step: "poll", Field: "items[0].ok"}},
			[]string{`when: field "items[0].ok" has an array index`},
		},
		{
			"equals an array",
			cond.Gate{Cond: cond.Cond{Step: "poll", Field: "ok", Equals: []any{int64(1)}}},
			[]string{"when: equals must be a string, integer, float or boolean, got an array"},
		},
		{
			"equals a table",
			cond.Gate{Cond: cond.Cond{Step: "poll", Field: "ok", Equals: map[string]any{}}},
			[]string{"when: equals must be a string, integer, float or boolean, got a table"},
		},
		{
			"equals a date",
			cond.Gate{Cond: cond.Cond{Step: "poll", Field: "ok", Equals: time.Time{}}},
			[]string{"when: equals must be a string, integer, float or boolean, got time.Time"},
		},
		{
			"equals NaN",
			cond.Gate{Cond: cond.Cond{Step: "poll", Field: "ok", Equals: math.NaN()}},
			[]string{"when: equals must be a finite number, got NaN"},
		},
		{
			"equals infinity",
			cond.Gate{Cond: cond.Cond{Step: "poll", Field: "ok", Equals: math.Inf(1)}},
			[]string{"when: equals must be a finite number, got +Inf"},
		},
		{
			"every error at once",
			cond.Gate{Cond: cond.Cond{Step: "fetch", Field: "a..b", Equals: []any{}}, Unless: true},
			[]string{
				`unless: step "fetch" is not an earlier step`,
				`unless: field "a..b" has an empty key`,
				"unless: equals must be",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkErrors(t, tt.gate.Check(earlier), tt.want)
		})
	}
}

func TestGateCheckFirstStep(t *testing.T) {
	gate := cond.Gate{Cond: cond.Cond{Step: "start", Field: "ok"}}
	checkErrors(t, gate.Check(nil), []string{`when: step "start" is not an earlier step`})
}

func TestCondCheckUntil(t *testing.T) {
	tests := []struct {
		name string
		cond cond.Cond
		want []string
	}{
		{"field and equals", cond.Cond{Field: "state", Equals: "done"}, nil},
		{"field alone", cond.Cond{Field: "data.ready"}, nil},
		{
			"a step",
			cond.Cond{Step: "start", Field: "state"},
			[]string{"until: takes no step or input; it reads the step's own result"},
		},
		{
			"the input",
			cond.Cond{Input: true, Field: "state"},
			[]string{"until: takes no step or input"},
		},
		{"no field", cond.Cond{Equals: "done"}, []string{"until: field needs a path"}},
		{
			"bad equals",
			cond.Cond{Field: "state", Equals: map[string]any{}},
			[]string{"until: equals must be a string, integer, float or boolean, got a table"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkErrors(t, tt.cond.CheckUntil(), tt.want)
		})
	}
}

// checkErrors fails t unless errs has one error per entry of want, each
// holding that entry.
func checkErrors(t *testing.T, errs []error, want []string) {
	t.Helper()
	if len(errs) != len(want) {
		t.Fatalf("got %d errors %v, want %d: %q", len(errs), errs, len(want), want)
	}
	for i, err := range errs {
		if !strings.Contains(err.Error(), want[i]) {
			t.Errorf("error %d = %q, want it to hold %q", i, err, want[i])
		}
	}
}
