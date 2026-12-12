package client

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/flows/internal/app"
)

// holdingServer answers every request after hold, or when the client
// leaves; GET /api/wait answers {"reason":"timeout"}, any other route {}.
func holdingServer(t *testing.T, hold time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(hold):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/wait" {
			_, _ = w.Write([]byte(`{"reason":"timeout"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestWaitOutlivesTheDefaultTimeout: a wait that serve holds longer than
// the default timeout still gets its answer, while another call to the
// same slow serve is cut at the default timeout.
func TestWaitOutlivesTheDefaultTimeout(t *testing.T) {
	const hold = 200 * time.Millisecond
	srv := holdingServer(t, hold)
	c := New(srv.URL)
	c.timeout = 20 * time.Millisecond
	c.waitMargin = 5 * time.Second

	res, err := c.Wait(t.Context(), WaitRequest{Prefixes: []string{"demo."}, Timeout: hold})
	if err != nil {
		t.Fatalf("Wait held %s with a default timeout of %s: %v", hold, c.timeout, err)
	}
	if res.Reason != "timeout" {
		t.Errorf("Wait = %+v, want reason timeout", res)
	}

	_, err = c.Get(t.Context(), "demo.k1")
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "no answer") {
		t.Errorf("Get from a serve that holds %s = %v, want it cut at %s", hold, err, c.timeout)
	}
}

// TestWaitEndsAfterItsTimeoutAndTheMargin: a serve that never answers a
// wait does not hold the client forever.
func TestWaitEndsAfterItsTimeoutAndTheMargin(t *testing.T) {
	srv := holdingServer(t, time.Hour)
	c := New(srv.URL)
	c.waitMargin = 50 * time.Millisecond

	start := time.Now()
	_, err := c.Wait(t.Context(), WaitRequest{IDs: []string{"demo.k1"}, Timeout: 0})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait on a serve that never answers = %v, want the deadline", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("Wait gave up after %s, want about the %s margin", took, c.waitMargin)
	}
}

// TestWaitSendsTheSelection: ids and prefixes repeat in the query, and the
// timeout is always sent, 0s included, since serve reads a missing one as
// its longest hold.
func TestWaitSendsTheSelection(t *testing.T) {
	queries := make(chan url.Values, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries <- r.URL.Query()
		_, _ = w.Write([]byte(`{"reason":"timeout"}`))
	}))
	defer srv.Close()

	_, err := New(srv.URL).Wait(t.Context(), WaitRequest{
		IDs:      []string{"demo.k1", "demo.k2"},
		Prefixes: []string{"other."},
		For:      "ack",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := <-queries
	want := map[string][]string{
		"id":      {"demo.k1", "demo.k2"},
		"prefix":  {"other."},
		"for":     {"ack"},
		"timeout": {"0s"},
	}
	for k, v := range want {
		if !slices.Equal(got[k], v) {
			t.Errorf("query %s = %v, want %v", k, got[k], v)
		}
	}
}

// TestShutdownIsItsOwnError: a 503 from GET /api/wait is ErrShutdown; a
// 503 from any other route stays an *APIError with the status.
func TestShutdownIsItsOwnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"flows: the wait ended: the server is shutting down"}`))
	}))
	defer srv.Close()
	c := New(srv.URL)

	_, err := c.Wait(t.Context(), WaitRequest{IDs: []string{"demo.k1"}})
	if !errors.Is(err, ErrShutdown) {
		t.Errorf("Wait answered 503 = %v, want ErrShutdown", err)
	}
	_, err = c.Get(t.Context(), "demo.k1")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable ||
		errors.Is(err, ErrShutdown) {
		t.Errorf("Get answered 503 = %#v, want an *APIError with 503 that is not ErrShutdown", err)
	}
}

// TestAPIErrorCarriesStatusAndMessage: an error answer keeps its status
// and serve's message; the message prints without serve's "flows: "
// prefix, and an answer with no JSON error says its status.
func TestAPIErrorCarriesStatusAndMessage(t *testing.T) {
	tests := []struct {
		name    string
		code    int
		body    string
		message string
		printed string
	}{
		{
			name:    "json error",
			code:    http.StatusNotFound,
			body:    `{"error":"flows: unknown workflow \"nope\""}`,
			message: `flows: unknown workflow "nope"`,
			printed: `unknown workflow "nope"`,
		},
		{
			name:    "no json",
			code:    http.StatusBadGateway,
			body:    "upstream down",
			message: "serve answered 502 Bad Gateway",
			printed: "serve answered 502 Bad Gateway",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(
				http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tc.code)
					_, _ = w.Write([]byte(tc.body))
				}),
			)
			defer srv.Close()

			_, err := New(srv.URL).Start(t.Context(), "nope", "k1", nil)
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("Start = %v, want an *APIError", err)
			}
			if apiErr.Status != tc.code || apiErr.Message != tc.message ||
				err.Error() != tc.printed {
				t.Errorf("APIError = %d %q printing %q, want %d %q printing %q",
					apiErr.Status, apiErr.Message, err.Error(), tc.code, tc.message, tc.printed)
			}
		})
	}
}

// TestStateReadsTheSchedule: every field of a schedule as serve encodes it
// arrives in State, and a workflow with no schedule has none.
func TestStateReadsTheSchedule(t *testing.T) {
	at := time.Date(2026, 12, 12, 6, 30, 0, 0, time.UTC)
	sent := app.ScheduleState{
		Spec: "every 15m", Overlap: "wait", Next: at.Add(15 * time.Minute), Last: at,
		Run: "demo.at-2026-12-12-0630z", Skipped: app.SkipWaiting,
		BlockedBy: "demo.at-2026-12-12-0615z", Dropped: 3, DroppedSinceStart: 2,
		Error: "read: fault",
	}
	st := stateOf(t, app.State{Workflows: []app.WorkflowState{
		{Name: "demo", Schedule: &sent}, {Name: "plain"},
	}})
	if len(st.Workflows) != 2 || st.Workflows[0].Schedule == nil ||
		st.Workflows[1].Schedule != nil {
		t.Fatalf("State workflows = %+v, want demo with a schedule and plain without", st.Workflows)
	}
	want := ScheduleState(sent)
	if got := *st.Workflows[0].Schedule; got != want {
		t.Errorf("State schedule = %+v, want %+v", got, want)
	}
}

// TestStateReadsThePipeline: what starts a workflow, what it emits and
// who consumes that, as serve encodes them, arrive in State.
func TestStateReadsThePipeline(t *testing.T) {
	sent := app.WorkflowState{
		Name:     "build",
		StartsOn: app.StartsOn{Kinds: []string{"demo.push"}, Schedule: "daily 07:30"},
		WakesOn:  []string{"demo.retry"},
		Emits:    app.Emits{Completed: "demo.built", Failed: "demo.build-failed"},
		Consumers: []app.Consumer{
			{Kind: "demo.build-failed", Workflow: "report", Via: "wake"},
			{Kind: "demo.built", Workflow: "test", Via: "on"},
		},
	}
	st := stateOf(t, app.State{Workflows: []app.WorkflowState{sent}})
	if len(st.Workflows) != 1 {
		t.Fatalf("State workflows = %+v, want build alone", st.Workflows)
	}
	got := st.Workflows[0]
	consumers := make([]Consumer, 0, len(sent.Consumers))
	for _, c := range sent.Consumers {
		consumers = append(consumers, Consumer(c))
	}
	if !reflect.DeepEqual(got.StartsOn, StartsOn(sent.StartsOn)) ||
		!reflect.DeepEqual(got.WakesOn, sent.WakesOn) || got.Emits != Emits(sent.Emits) ||
		!reflect.DeepEqual(got.Consumers, consumers) {
		t.Errorf("State pipeline of build = %+v, want %+v", got, sent)
	}
}

// TestStateReadsTheSandbox: the mode, the label and each grant list of a
// workflow's sandbox, as serve encodes them, arrive in State.
func TestStateReadsTheSandbox(t *testing.T) {
	sent := app.SandboxState{
		Mode: app.SandboxGranted, Label: "flows.fetch", Hosts: []string{"api.example.com"},
		Reads: []string{"/data/demo/in"}, Writes: []string{"/data/demo/out"},
	}
	st := stateOf(t, app.State{Workflows: []app.WorkflowState{{Name: "fetch", Sandbox: sent}}})
	if len(st.Workflows) != 1 {
		t.Fatalf("State workflows = %+v, want fetch alone", st.Workflows)
	}
	if got := st.Workflows[0].Sandbox; !reflect.DeepEqual(got, SandboxState(sent)) {
		t.Errorf("State sandbox of fetch = %+v, want %+v", got, sent)
	}
}

// stateOf returns what State reads from a serve that answers GET
// /api/state with sent, encoded as serve encodes it.
func stateOf(t *testing.T, sent app.State) State {
	t.Helper()
	body, err := json.Marshal(sent)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	st, err := New(srv.URL).State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// TestRefusedConnectionSaysServeIsNotRunning: with nothing on the port,
// every call says serve is not reachable and points at doctor.
func TestRefusedConnectionSaysServeIsNotRunning(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	_ = ln.Close()

	_, err = New(base).State(t.Context())
	if err == nil {
		t.Fatal("State with nothing listening succeeded")
	}
	for _, want := range []string{"not reachable at " + base, "flows serve", "flows doctor"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}
