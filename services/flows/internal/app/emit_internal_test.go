package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mad01/moon-kit/notify"
	"github.com/mad01/thismoon/services/flows/internal/flow"
)

// TestRefusedStatusReadsNotifySend pins the text form of the error
// notify.Send returns for a refusal, which refusedStatus reads: a change
// to that text in moon-kit/notify fails here, not as an emit retried for days.
func TestRefusedStatusReadsNotifySend(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		final  bool
	}{
		{http.StatusBadRequest, `{"error":"bad kind"}`, true},
		{http.StatusRequestEntityTooLarge, `{"error":"too big"}`, true},
		{http.StatusNotFound, ``, true},
		{http.StatusRequestTimeout, `{"error":"slow"}`, false},
		{http.StatusTooManyRequests, `{"error":"later"}`, false},
		{http.StatusServiceUnavailable, `{"error":"down"}`, false},
		{http.StatusInternalServerError, `{"error":"disk full"}`, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		err := notify.Send(context.Background(), srv.URL, notify.Event{Source: "demo", Title: "t"})
		srv.Close()
		status, ok := refusedStatus(err)
		if !ok || status != tc.status {
			t.Errorf("refusedStatus(%v) = %d, %v; want %d, true", err, status, ok, tc.status)
		}
		if got := finalRefusal(status); got != tc.final {
			t.Errorf("finalRefusal(%d) = %v, want %v", status, got, tc.final)
		}
	}
	for _, err := range []error{
		nil,
		errors.New("notify: post event: connection refused"),
		errors.New("notify: events service returned 4xx"),
		errors.New("notify: events service returned 4130: x"),
	} {
		if status, ok := refusedStatus(err); ok {
			t.Errorf("refusedStatus(%v) = %d, true; want false", err, status)
		}
	}
}

// TestEmitDataCap: data at the cap is sent whole; one byte over it leaves
// the step results out, and a failed run's data keeps its error and failed
// step either way.
func TestEmitDataCap(t *testing.T) {
	failure := &flow.Failure{Step: "s", Error: "exit code 3"}
	for _, f := range []*flow.Failure{nil, failure} {
		envelope, err := emitDataOf(flow.State{
			Run: "demo.k1", Workflow: "demo",
			Steps: map[string]json.RawMessage{"s": json.RawMessage(`""`)},
		}, f)
		if err != nil {
			t.Fatal(err)
		}
		fill := maxEmitData - len(envelope) // the string that takes the data to the cap
		for _, tc := range []struct {
			fill     int
			leftOut  bool
			contains string
		}{
			{fill, false, `"steps":{"s":"aaa`},
			{fill + 1, true, `"steps_left_out":true`},
		} {
			result, err := json.Marshal(strings.Repeat("a", tc.fill))
			if err != nil {
				t.Fatal(err)
			}
			state := flow.State{
				Run: "demo.k1", Workflow: "demo", Input: json.RawMessage(`{"in":1}`),
				Steps: map[string]json.RawMessage{"s": result},
			}
			data, err := emitDataOf(state, f)
			if err != nil {
				t.Fatal(err)
			}
			if tc.leftOut == (len(data) > 200) || !strings.Contains(string(data), tc.contains) {
				t.Errorf("fill %d: data of %d bytes, %.60s...; want steps left out: %v",
					tc.fill, len(data), data, tc.leftOut)
			}
			if strings.Contains(string(data), `"input"`) {
				t.Errorf("fill %d: data holds the input", tc.fill)
			}
			if !tc.leftOut && len(data) != maxEmitData {
				t.Errorf("fill %d: data of %d bytes, want exactly the cap %d",
					tc.fill, len(data), maxEmitData)
			}
			failed := strings.Contains(string(data), `"error":"exit code 3","failed_step":"s"`)
			if failed != (f != nil) {
				t.Errorf("fill %d, failure %v: data %.60s...%s; want error and failed_step: %v",
					tc.fill, f, data, data[max(0, len(data)-60):], f != nil)
			}
		}
	}
}

// TestEmitDataRounds: the data carries the rounds of each repeat when the
// run has any, also when the step results are left out, and no rounds key
// when it has none.
func TestEmitDataRounds(t *testing.T) {
	big, err := json.Marshal(strings.Repeat("a", maxEmitData))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		rounds map[string]int
		result json.RawMessage
		want   string
	}{
		{
			"none",
			map[string]int{},
			json.RawMessage(`{"ok":true}`),
			`{"run":"demo.k1","workflow":"demo","steps":{"poll":{"ok":true}}}`,
		},
		{
			"one repeat",
			map[string]int{"poll": 4},
			json.RawMessage(`{"ok":true}`),
			`{"run":"demo.k1","workflow":"demo","steps":{"poll":{"ok":true}},"rounds":{"poll":4}}`,
		},
		{
			"steps left out",
			map[string]int{"poll": 4},
			big,
			`{"run":"demo.k1","workflow":"demo","steps_left_out":true,"rounds":{"poll":4}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := emitDataOf(flow.State{
				Run: "demo.k1", Workflow: "demo",
				Steps:  map[string]json.RawMessage{"poll": tc.result},
				Rounds: tc.rounds,
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != tc.want {
				t.Errorf("data = %.200s, want %s", data, tc.want)
			}
		})
	}
}

// TestRootOf: a run passes on the root tag of the event that started it,
// and is its own root, by its key, when its input holds none.
func TestRootOf(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  string
	}{
		{`{"kind":"a.done","tags":{"workflow":"a","run":"a.k1","root":"k0"}}`, "k0"},
		{`{"kind":"demo.hello","tags":{"subject":"s1"}}`, "x.y"},
		{`{"kind":"demo.hello"}`, "x.y"},
		{`{"schedule":{"at":"2026-12-12T06:30:00Z","spec":"daily 07:30"}}`, "x.y"},
		{`{"tags":{"root":""}}`, "x.y"},
		{`{"tags":{"root":7}}`, "x.y"},
		{`{"tags":"root"}`, "x.y"},
		{`"text"`, "x.y"},
		{`null`, "x.y"},
		{``, "x.y"},
	} {
		state := flow.State{Run: "demo.x.y", Workflow: "demo", Input: json.RawMessage(tc.input)}
		if got := rootOf(state); got != tc.want {
			t.Errorf("rootOf(input %s) = %q, want %q", tc.input, got, tc.want)
		}
	}
}
