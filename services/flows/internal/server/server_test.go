package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mad01/thismoon/buildinfo"
	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/services/flows/internal/app/apptest"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

// testInfo is the build metadata the test server reports on /version.
var testInfo = buildinfo.Info{
	Version:   "test-sha",
	Commit:    "0123456789abcdef0123456789abcdef01234567",
	Tag:       "flows/v0.0.0",
	BuildTime: "2026-12-11T09:00:00Z",
}

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// TestMain drops the request log, a line per request, which would bury a
// failure in the test output.
func TestMain(m *testing.M) {
	log.SetOutput(io.Discard)
	os.Exit(m.Run())
}

// testServer is a running app behind a loopback server.
type testServer struct {
	url    string
	client *http.Client
	app    *app.App
	clock  *apptest.Clock
	cancel context.CancelFunc // ends the base context: held requests and the app's loops
}

// start runs an app for workflows on a fake clock at t0, behind a loopback
// server whose base context ends at cleanup, or earlier by ts.cancel.
func start(t *testing.T, cfg config.Config) *testServer {
	t.Helper()
	clock := apptest.NewClock(t0)
	a, err := app.New(cfg, t.TempDir(), clock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		a.Run(ctx)
	}()
	srv := httptest.NewUnstartedServer(New(a, testInfo).Handler())
	srv.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	srv.Start()
	t.Cleanup(func() {
		cancel()
		srv.Close()
		<-ran
	})
	return &testServer{url: srv.URL, client: srv.Client(), app: a, clock: clock, cancel: cancel}
}

// do sends one request with body as JSON, when not nil, and returns the
// status and the body. A POST says its body is JSON, also when it is empty.
func (ts *testServer) do(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, ts.url+path, r)
	if err != nil {
		t.Fatal(err)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	return ts.send(t, req)
}

// send sends req as it is and returns the status and the body.
func (ts *testServer) send(t *testing.T, req *http.Request) (int, []byte) {
	t.Helper()
	method, path := req.Method, req.URL.Path
	resp, err := ts.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, data
}

// want sends one request and fails the test unless it answers code; it
// decodes a JSON answer into out, when out is not nil.
func (ts *testServer) want(t *testing.T, code int, method, path string, body, out any) {
	t.Helper()
	got, data := ts.do(t, method, path, body)
	if got != code {
		t.Fatalf("%s %s = %d %s, want %d", method, path, got, data, code)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s %s: decode %s: %v", method, path, data, err)
		}
	}
}

func (ts *testServer) startRun(t *testing.T, name, key string) {
	t.Helper()
	ts.want(t, http.StatusCreated, http.MethodPost, "/api/runs",
		map[string]any{"workflow": name, "key": key, "input": map[string]string{"key": key}}, nil)
}

func (ts *testServer) get(t *testing.T, id string) workflow.Info {
	t.Helper()
	var in workflow.Info
	ts.want(t, http.StatusOK, http.MethodGet, "/api/runs/"+id, nil, &in)
	return in
}

// waitRun polls the run id until ok holds for it, and returns it.
func (ts *testServer) waitRun(t *testing.T, id string, ok func(workflow.Info) bool) workflow.Info {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		code, data := ts.do(t, http.MethodGet, "/api/runs/"+id, nil)
		var in workflow.Info
		if code == http.StatusOK {
			if err := json.Unmarshal(data, &in); err != nil {
				t.Fatal(err)
			}
			if ok(in) {
				return in
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s never got there; last answer %d %s", id, code, data)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// reached waits, through GET /api/wait, until the run id waits on name. A
// run file shows a save a moment before the wait sees it, so a test that
// reads the wait next waits this way.
func (ts *testServer) reached(t *testing.T, id, name string) {
	t.Helper()
	r := reply(t, ts.waitAsync(t, "id="+id+"&for="+name+"&timeout=10s"))
	if r.result.Reason != app.ReasonWaiting {
		t.Fatalf("run %s never waited on %s: %d %+v", id, name, r.code, r.result)
	}
}

func hasStatus(s workflow.Status) func(workflow.Info) bool {
	return func(in workflow.Info) bool { return in.Status == s }
}

func waitsOn(name string) func(workflow.Info) bool {
	return func(in workflow.Info) bool { return in.Status == workflow.StatusWaiting && in.Wait == name }
}

// errText returns the message of a JSON error answer, or data as it is.
func errText(data []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &e) != nil || e.Error == "" {
		return string(data)
	}
	return e.Error
}

// waitResult is the answer of GET /api/wait.
type waitResult struct {
	Reason string         `json:"reason"`
	Run    *workflow.Info `json:"run"`
}

// waitAsync starts GET /api/wait?query and returns where its status and
// answer arrive.
func (ts *testServer) waitAsync(t *testing.T, query string) <-chan waitReply {
	t.Helper()
	out := make(chan waitReply, 1)
	go func() {
		resp, err := ts.client.Get(ts.url + "/api/wait?" + query)
		if err != nil {
			out <- waitReply{err: err}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		var r waitReply
		r.code = resp.StatusCode
		r.err = json.NewDecoder(resp.Body).Decode(&r.result)
		out <- r
	}()
	return out
}

type waitReply struct {
	code   int
	result waitResult
	err    error
}

// reply returns what arrives on ch, failing the test when nothing does
// within a few seconds.
func reply(t *testing.T, ch <-chan waitReply) waitReply {
	t.Helper()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("wait: %v", r.err)
		}
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("the wait did not return")
		return waitReply{}
	}
}

// sh is a run step that runs script with sh, with args as $1 and on.
func sh(name, script string, args ...string) config.Step {
	return config.Step{
		Name:    name,
		Kind:    config.StepRun,
		Run:     append([]string{"sh", "-c", script, "sh"}, args...),
		Tries:   1,
		Timeout: 10 * time.Second,
	}
}

func waitStep(name string) config.Step {
	return config.Step{Name: name, Kind: config.StepWait}
}

// flowDef is a workflow with its sandbox off: one built by hand has no
// settings, and app.New refuses a sandboxed workflow without them.
func flowDef(name string, steps ...config.Step) config.Workflow {
	return config.Workflow{Name: name, Workers: 1, SandboxOff: true, Steps: steps}
}

// okStep is a run step that prints {"ok":true}.
var okStep = sh("work", `echo '{"ok":true}'`)

func TestHealthz(t *testing.T) {
	ts := start(t, config.Config{})
	code, body := ts.do(t, http.MethodGet, "/healthz", nil)
	if code != http.StatusOK || string(body) != "ok" {
		t.Fatalf("GET /healthz = %d %q, want 200 ok", code, body)
	}
}

// TestVersion pins the cross-tool convention: /version serves the four-key
// build metadata object, so status and doctor parse flows like any sibling.
func TestVersion(t *testing.T) {
	ts := start(t, config.Config{})
	var got map[string]string
	ts.want(t, http.StatusOK, http.MethodGet, "/version", nil, &got)
	want := map[string]string{
		"version":    testInfo.Version,
		"commit":     testInfo.Commit,
		"tag":        testInfo.Tag,
		"build_time": testInfo.BuildTime,
	}
	if len(got) != len(want) {
		t.Fatalf("GET /version keys = %v, want exactly %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("GET /version %s = %q, want %q", k, got[k], v)
		}
	}
}

// TestOnlyTheseRoutes holds the API to its routes: another method on a
// route is refused, and no other path answers. The page answers at / alone.
func TestOnlyTheseRoutes(t *testing.T) {
	ts := start(t, config.Config{})
	tests := []struct {
		method, path string
		want         int
	}{
		{http.MethodPost, "/healthz", http.StatusMethodNotAllowed},
		{http.MethodPost, "/version", http.StatusMethodNotAllowed},
		{http.MethodDelete, "/api/runs", http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/runs/demo.k1", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/runs/demo.k1/values", http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/wait", http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/state", http.StatusMethodNotAllowed},
		{http.MethodPost, "/", http.StatusMethodNotAllowed},
		{http.MethodGet, "/index.html", http.StatusNotFound},
		{http.MethodPost, "/webkit/webkit.css", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/events", http.StatusNotFound},
		{http.MethodGet, "/api/runs/demo.k1/steps", http.StatusNotFound},
	}
	for _, tc := range tests {
		if code, _ := ts.do(t, tc.method, tc.path, nil); code != tc.want {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, code, tc.want)
		}
	}
}

func TestStartThenGet(t *testing.T) {
	ts := start(t, config.Config{Workflows: []config.Workflow{flowDef("demo", okStep)}})
	body := map[string]any{"workflow": "demo", "key": "k1", "input": map[string]int{"n": 1}}

	var res struct {
		ID      string `json:"id"`
		Created bool   `json:"created"`
	}
	ts.want(t, http.StatusCreated, http.MethodPost, "/api/runs", body, &res)
	if res.ID != "demo.k1" || !res.Created {
		t.Fatalf("first start = %+v, want demo.k1 created", res)
	}
	ts.want(t, http.StatusOK, http.MethodPost, "/api/runs", body, &res)
	if res.ID != "demo.k1" || res.Created {
		t.Fatalf("second start = %+v, want demo.k1 not created", res)
	}

	in := ts.waitRun(t, "demo.k1", hasStatus(workflow.StatusCompleted))
	var out struct {
		Input map[string]int             `json:"input"`
		Steps map[string]json.RawMessage `json:"steps"`
	}
	if err := json.Unmarshal(in.Output, &out); err != nil {
		t.Fatalf("decode output %s: %v", in.Output, err)
	}
	if out.Input["n"] != 1 || string(out.Steps["work"]) != `{"ok":true}` {
		t.Errorf("output = %s, want the input and the step's result", in.Output)
	}
}

func TestStartRefusals(t *testing.T) {
	ts := start(t, config.Config{Workflows: []config.Workflow{flowDef("demo", okStep)}})
	tests := []struct {
		name string
		body string
		want int
		says string
	}{
		{
			"unknown workflow",
			`{"workflow":"nope","key":"k1"}`,
			http.StatusNotFound,
			`unknown workflow "nope"`,
		},
		{"no workflow", `{"key":"k1"}`, http.StatusBadRequest, "needs the name of its workflow"},
		{"upper case key", `{"workflow":"demo","key":"K1"}`, http.StatusBadRequest, `key "K1"`},
		{"empty key", `{"workflow":"demo","key":""}`, http.StatusBadRequest, `key ""`},
		{
			"key too long",
			`{"workflow":"demo","key":"` + strings.Repeat("k", 124) + `"}`,
			http.StatusBadRequest,
			"1 to 128",
		},
		{"not json", `{"workflow":`, http.StatusBadRequest, "decode body"},
		{
			"unknown field",
			`{"workflow":"demo","key":"k1","inputs":1}`,
			http.StatusBadRequest,
			"inputs",
		},
		{"two values", `{"workflow":"demo","key":"k1"}{}`, http.StatusBadRequest, "more than one"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := ts.client.Post(
				ts.url+"/api/runs",
				"application/json",
				strings.NewReader(tc.body),
			)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			data, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tc.want || !strings.Contains(errText(data), tc.says) {
				t.Errorf(
					"POST /api/runs %s = %d %s, want %d saying %q",
					tc.body,
					resp.StatusCode,
					data,
					tc.want,
					tc.says,
				)
			}
		})
	}
	t.Run("body over the cap", func(t *testing.T) {
		big := `{"workflow":"demo","key":"k1","input":"` + strings.Repeat("a", maxBody) + `"}`
		resp, err := ts.client.Post(ts.url+"/api/runs", "application/json", strings.NewReader(big))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("a body over %d bytes = %d, want 400", maxBody, resp.StatusCode)
		}
	})
}

func TestList(t *testing.T) {
	ts := start(t, config.Config{Workflows: []config.Workflow{
		flowDef("demo", okStep, waitStep("ack")),
		flowDef("other", okStep),
	}})
	// Each run is a second younger than the one before.
	for _, id := range []string{"demo.b", "other.a", "demo.a", "demo.c"} {
		name, key, _ := strings.Cut(id, ".")
		ts.startRun(t, name, key)
		ts.clock.Add(time.Second)
	}
	for _, id := range []string{"demo.b", "demo.a", "demo.c"} {
		ts.waitRun(t, id, waitsOn("ack"))
	}
	ts.waitRun(t, "other.a", hasStatus(workflow.StatusCompleted))

	tests := []struct {
		query string
		want  []string
	}{
		{"", []string{"demo.b", "other.a", "demo.a", "demo.c"}},
		{"workflow=demo", []string{"demo.b", "demo.a", "demo.c"}},
		{"status=completed", []string{"other.a"}},
		{"status=waiting&limit=2", []string{"demo.b", "demo.a"}},
		{"prefix=demo.a", []string{"demo.a"}},
		{"prefix=o", []string{"other.a"}},
		{"prefix=nope", []string{}},
		{"workflow=other&prefix=demo", []string{}},
	}
	for _, tc := range tests {
		var runs []workflow.Info
		ts.want(t, http.StatusOK, http.MethodGet, "/api/runs?"+tc.query, nil, &runs)
		got := []string{}
		for _, in := range runs {
			got = append(got, in.ID)
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("GET /api/runs?%s = %v, want %v", tc.query, got, tc.want)
		}
	}

	for query, code := range map[string]int{
		"status=done":   http.StatusBadRequest,
		"limit=-1":      http.StatusBadRequest,
		"limit=x":       http.StatusBadRequest,
		"workflow=nope": http.StatusNotFound,
	} {
		if got, body := ts.do(t, http.MethodGet, "/api/runs?"+query, nil); got != code {
			t.Errorf("GET /api/runs?%s = %d %s, want %d", query, got, body, code)
		}
	}
}

func TestGetRefusals(t *testing.T) {
	ts := start(t, config.Config{Workflows: []config.Workflow{flowDef("demo", okStep)}})
	for path, code := range map[string]int{
		"/api/runs/demo.none": http.StatusNotFound,
		"/api/runs/nope.k1":   http.StatusNotFound,
		"/api/runs/Demo.K1":   http.StatusBadRequest,
	} {
		if got, body := ts.do(t, http.MethodGet, path, nil); got != code {
			t.Errorf("GET %s = %d %s, want %d", path, got, body, code)
		}
	}
}

// gated is workflow demo: a step that waits for the file $1 to exist, then
// a wait step ack. It returns the workflow and the file.
func gated(t *testing.T) (config.Workflow, string) {
	release := filepath.Join(t.TempDir(), "release")
	return flowDef("demo",
		sh("gate", `while [ ! -e "$1" ]; do sleep 0.002; done`, release),
		waitStep("ack"),
	), release
}

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWaitBlocksThenReturnsWaitingAndFinished(t *testing.T) {
	def, release := gated(t)
	ts := start(t, config.Config{Workflows: []config.Workflow{def}})
	ts.startRun(t, "demo", "k1")
	ts.waitRun(t, "demo.k1", hasStatus(workflow.StatusRunning))

	waiting := ts.waitAsync(t, "id=demo.k1&for=ack")
	select {
	case r := <-waiting:
		t.Fatalf("the wait returned while the run was still in its first step: %+v", r)
	case <-time.After(5 * time.Millisecond):
	}
	touch(t, release)
	r := reply(t, waiting)
	if r.code != http.StatusOK || r.result.Reason != app.ReasonWaiting ||
		r.result.Run == nil || r.result.Run.ID != "demo.k1" || r.result.Run.Wait != "ack" {
		t.Fatalf("wait = %d %+v, want waiting with demo.k1 at ack", r.code, r.result)
	}

	ts.want(t, http.StatusNoContent, http.MethodPost, "/api/runs/demo.k1/values",
		map[string]any{"name": "ack", "value": true}, nil)
	r = reply(t, ts.waitAsync(t, "id=demo.k1"))
	if r.result.Reason != app.ReasonFinished || r.result.Run.Status != workflow.StatusCompleted {
		t.Fatalf("wait by id after the send = %+v, want finished and completed", r.result)
	}
	var out struct {
		Steps map[string]json.RawMessage `json:"steps"`
	}
	if err := json.Unmarshal(r.result.Run.Output, &out); err != nil ||
		string(out.Steps["ack"]) != "true" {
		t.Errorf("output %s, want steps.ack true", r.result.Run.Output)
	}
}

func TestWaitByPrefixPicksTheOldest(t *testing.T) {
	ts := start(t, config.Config{Workflows: []config.Workflow{
		flowDef("demo", waitStep("ack")),
		flowDef("demo-two", waitStep("ack")),
	}})
	for _, id := range []string{"demo-two.a", "demo.c", "demo.b"} {
		name, key, _ := strings.Cut(id, ".")
		ts.startRun(t, name, key)
		ts.reached(t, id, "ack")
		ts.clock.Add(time.Second)
	}
	r := reply(t, ts.waitAsync(t, "prefix=demo.&for=ack&timeout=0s"))
	if r.result.Reason != app.ReasonWaiting || r.result.Run.ID != "demo.c" {
		t.Fatalf("wait by prefix demo. = %+v, want the oldest demo run, demo.c", r.result)
	}
	r = reply(t, ts.waitAsync(t, "prefix=demo&timeout=0s"))
	if r.result.Run == nil || r.result.Run.ID != "demo-two.a" {
		t.Fatalf("wait by prefix demo = %+v, want demo-two.a, the oldest of both", r.result)
	}
}

func TestWaitTimesOut(t *testing.T) {
	ts := start(t, config.Config{Workflows: []config.Workflow{
		flowDef("demo", waitStep("ack"), waitStep("later")),
	}})
	ts.startRun(t, "demo", "k1")
	ts.reached(t, "demo.k1", "ack")
	for _, query := range []string{
		"id=demo.k1&for=later&timeout=5ms", "prefix=demo.none.&timeout=5ms", "prefix=demo.&for=later&timeout=0s",
	} {
		r := reply(t, ts.waitAsync(t, query))
		if r.code != http.StatusOK || r.result.Reason != app.ReasonTimeout || r.result.Run != nil {
			t.Errorf("wait %s = %d %+v, want timeout with no run", query, r.code, r.result)
		}
	}
}

// TestWaitOnARunThatDoesNotExist: a wait by id for a run that does not
// exist answers 404 at once, whatever its timeout; a wait by prefix holds
// for runs that start later.
func TestWaitOnARunThatDoesNotExist(t *testing.T) {
	ts := start(t, config.Config{Workflows: []config.Workflow{flowDef("demo", waitStep("ack"))}})
	ts.startRun(t, "demo", "k1")
	ts.reached(t, "demo.k1", "ack")
	r := reply(t, ts.waitAsync(t, "id=demo.k1&id=demo.none&timeout=30m"))
	if r.code != http.StatusNotFound {
		t.Errorf("wait on demo.k1 and demo.none = %d %+v, want 404", r.code, r.result)
	}
	code, body := ts.do(t, http.MethodGet, "/api/wait?id=demo.none&timeout=30m", nil)
	if code != http.StatusNotFound || !strings.Contains(errText(body), "run demo.none") {
		t.Errorf("wait on demo.none = %d %s, want 404 naming the run", code, body)
	}

	later := ts.waitAsync(t, "prefix=demo.k2&for=ack&timeout=30m")
	ts.startRun(t, "demo", "k2")
	if r := reply(t, later); r.result.Reason != app.ReasonWaiting || r.result.Run.ID != "demo.k2" {
		t.Errorf("wait by prefix = %d %+v, want demo.k2 waiting", r.code, r.result)
	}
}

func TestWaitOnARunAlreadyWaitingReturnsAtOnce(t *testing.T) {
	ts := start(t, config.Config{Workflows: []config.Workflow{flowDef("demo", waitStep("ack"))}})
	ts.startRun(t, "demo", "k1")
	ts.waitRun(t, "demo.k1", waitsOn("ack"))
	r := reply(t, ts.waitAsync(t, "id=demo.k1&for=ack&timeout=30m"))
	if r.result.Reason != app.ReasonWaiting || r.result.Run.ID != "demo.k1" {
		t.Fatalf("wait = %+v, want demo.k1 waiting", r.result)
	}
}

func TestManyWaitersAllReturn(t *testing.T) {
	ts := start(t, config.Config{Workflows: []config.Workflow{flowDef("demo", waitStep("ack"))}})
	const n = 20
	replies := make([]<-chan waitReply, n)
	for i := range replies {
		replies[i] = ts.waitAsync(t, "prefix=demo.&for=ack")
	}
	ts.startRun(t, "demo", "k1")
	for _, ch := range replies {
		if r := reply(t, ch); r.result.Reason != app.ReasonWaiting || r.result.Run.ID != "demo.k1" {
			t.Errorf("a waiter got %+v, want demo.k1 waiting", r.result)
		}
	}
}

func TestWaitEndsWithTheBaseContext(t *testing.T) {
	ts := start(t, config.Config{Workflows: []config.Workflow{flowDef("demo", waitStep("ack"))}})
	held := ts.waitAsync(t, "prefix=demo.&for=ack")
	ts.cancel()
	if r := reply(t, held); r.code != http.StatusServiceUnavailable {
		t.Fatalf("a wait at shutdown = %d %+v, want 503", r.code, r.result)
	}
}

func TestWaitRefusals(t *testing.T) {
	ts := start(t, config.Config{Workflows: []config.Workflow{flowDef("demo", waitStep("ack"))}})
	tests := []struct {
		query string
		want  int
		says  string
	}{
		{"for=ack", http.StatusBadRequest, "needs a run id or an id prefix"},
		{"id=demo.k1&timeout=31m", http.StatusBadRequest, "timeout must be"},
		{"id=demo.k1&timeout=soon", http.StatusBadRequest, "timeout must be"},
		{"id=demo.k1&timeout=-1s", http.StatusBadRequest, "timeout must be"},
		{"id=Demo.k1", http.StatusBadRequest, "run id"},
		{"prefix=", http.StatusBadRequest, "cannot be empty"},
		{"id=nope.k1", http.StatusNotFound, "unknown workflow"},
		{"prefix=nope.", http.StatusNotFound, "no declared workflow"},
		{"prefix=demo.&for=nack", http.StatusBadRequest, `wait step "nack"`},
	}
	for _, tc := range tests {
		code, body := ts.do(t, http.MethodGet, "/api/wait?"+tc.query, nil)
		if code != tc.want || !strings.Contains(errText(body), tc.says) {
			t.Errorf(
				"GET /api/wait?%s = %d %s, want %d saying %q",
				tc.query,
				code,
				body,
				tc.want,
				tc.says,
			)
		}
	}
}

func TestCancelAndSend(t *testing.T) {
	ts := start(t, config.Config{Workflows: []config.Workflow{
		flowDef("demo", waitStep("ack")),
		flowDef("done", okStep),
	}})
	ts.startRun(t, "demo", "k1")
	ts.waitRun(t, "demo.k1", waitsOn("ack"))
	ts.want(t, http.StatusNoContent, http.MethodPost, "/api/runs/demo.k1/cancel",
		map[string]string{"reason": "not needed"}, nil)
	if in := ts.get(t, "demo.k1"); in.Status != workflow.StatusCancelled ||
		in.Error != "not needed" {
		t.Fatalf("after cancel: %s %q, want cancelled with the reason", in.Status, in.Error)
	}
	ts.want(t, http.StatusNoContent, http.MethodPost, "/api/runs/demo.k1/cancel", nil, nil)

	ts.startRun(t, "done", "k1")
	ts.waitRun(t, "done.k1", hasStatus(workflow.StatusCompleted))
	tests := []struct {
		path string
		body any
		want int
	}{
		{"/api/runs/done.k1/cancel", nil, http.StatusConflict},
		{
			"/api/runs/done.k1/values",
			map[string]any{"name": "ack", "value": 1},
			http.StatusBadRequest,
		},
		{
			"/api/runs/demo.k1/values",
			map[string]any{"name": "ack", "value": 1},
			http.StatusConflict,
		},
		{"/api/runs/demo.none/cancel", nil, http.StatusNotFound},
		{"/api/runs/demo.none/values", map[string]any{"name": "ack"}, http.StatusNotFound},
		{"/api/runs/demo.k1/values", map[string]any{"value": 1}, http.StatusBadRequest},
		{"/api/runs/demo.k1/cancel", map[string]any{"why": "x"}, http.StatusBadRequest},
	}
	for _, tc := range tests {
		if code, body := ts.do(t, http.MethodPost, tc.path, tc.body); code != tc.want {
			t.Errorf("POST %s %v = %d %s, want %d", tc.path, tc.body, code, body, tc.want)
		}
	}
}

// TestSendNamesOnlyAWaitStep: a value for a name that is no wait step of
// the run's workflow is refused, with the wait steps named, and the run
// keeps nothing of it.
func TestSendNamesOnlyAWaitStep(t *testing.T) {
	ts := start(t, config.Config{Workflows: []config.Workflow{
		flowDef("demo", waitStep("ack"), waitStep("review")),
		flowDef("plain", sh("hold", `sleep 30`)),
	}})
	ts.startRun(t, "demo", "k1")
	ts.reached(t, "demo.k1", "ack")
	ts.startRun(t, "plain", "k1")
	for _, tc := range []struct {
		path, name, says string
	}{
		{"/api/runs/demo.k1/values", "nack", `workflow demo has no wait step "nack"; its wait steps: ack, review`},
		{"/api/runs/demo.k1/values", "_emit", `no wait step "_emit"`},
		{"/api/runs/plain.k1/values", "ack", `workflow plain has no wait step "ack"; it has no wait step`},
	} {
		code, body := ts.do(
			t,
			http.MethodPost,
			tc.path,
			map[string]any{"name": tc.name, "value": 1},
		)
		if code != http.StatusBadRequest || !strings.Contains(errText(body), tc.says) {
			t.Errorf(
				"send %s to %s = %d %s, want 400 saying %q",
				tc.name,
				tc.path,
				code,
				body,
				tc.says,
			)
		}
	}
	ts.want(t, http.StatusNoContent, http.MethodPost, "/api/runs/demo.k1/values",
		map[string]any{"name": "review", "value": 1}, nil)
}

// TestGuardRefusesWebPages: a request a web page could send is refused
// before it reaches a route: a foreign Host on any route, a cross-origin
// POST whatever its body, and a POST body that is not JSON. Nothing
// starts. The CLI's requests and the status page's own pass.
func TestGuardRefusesWebPages(t *testing.T) {
	ts := start(t, config.Config{Workflows: []config.Workflow{flowDef("demo", waitStep("ack"))}})
	port := ts.url[strings.LastIndex(ts.url, ":")+1:]
	startBody := `{"workflow":"demo","key":"k1"}`
	post := func(contentType string, headers map[string]string) *http.Request {
		req, err := http.NewRequest(
			http.MethodPost,
			ts.url+"/api/runs",
			strings.NewReader(startBody),
		)
		if err != nil {
			t.Fatal(err)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		return req
	}
	get := func(path, host string) *http.Request {
		req, err := http.NewRequest(http.MethodGet, ts.url+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		return req
	}
	refused := []struct {
		name string
		req  *http.Request
		want int
		says string
	}{
		{"text/plain from a page", post("text/plain", map[string]string{
			"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site",
		}), http.StatusForbidden, "another origin"},
		{"JSON from a foreign Origin", post("application/json", map[string]string{
			"Origin": "https://evil.example",
		}), http.StatusForbidden, "another origin"},
		{
			"a form",
			post("application/x-www-form-urlencoded", nil),
			http.StatusUnsupportedMediaType,
			"application/json",
		},
		{
			"text/plain",
			post("text/plain", nil),
			http.StatusUnsupportedMediaType,
			"application/json",
		},
		{"no content type", post("", nil), http.StatusUnsupportedMediaType, "application/json"},
		{
			"a rebound name",
			get("/api/state", "evil.example:"+port),
			http.StatusForbidden,
			`Host "evil.example:`,
		},
		{"loopback on another port", get("/api/runs", "127.0.0.1:1"), http.StatusForbidden, "Host"},
		{"no port", get("/", "localhost"), http.StatusForbidden, "Host"},
	}
	for _, tc := range refused {
		code, body := ts.send(t, tc.req)
		if code != tc.want || !strings.Contains(errText(body), tc.says) {
			t.Errorf("%s = %d %s, want %d saying %q", tc.name, code, body, tc.want, tc.says)
		}
	}
	if runs, err := ts.app.List(app.Filter{}); err != nil || len(runs) != 0 {
		t.Fatalf("runs after the refusals = %v, %v, want none", runs, err)
	}

	for _, host := range []string{"localhost:" + port, "127.0.0.1:" + port, "[::1]:" + port, "LOCALHOST:" + port} {
		if code, body := ts.send(t, get("/api/state", host)); code != http.StatusOK {
			t.Errorf("GET /api/state with Host %s = %d %s, want 200", host, code, body)
		}
	}
	// The page's own fetches: same origin, as a browser marks them.
	page := get("/api/runs?status=waiting", "localhost:"+port)
	page.Header.Set("Sec-Fetch-Site", "same-origin")
	page.Header.Set("Origin", "http://localhost:"+port)
	if code, body := ts.send(t, page); code != http.StatusOK {
		t.Errorf("the page's fetch = %d %s, want 200", code, body)
	}
	sameOrigin := post("application/json", map[string]string{
		"Origin": "http://127.0.0.1:" + port, "Sec-Fetch-Site": "same-origin",
	})
	if code, body := ts.send(t, sameOrigin); code != http.StatusCreated {
		t.Errorf("a same-origin start = %d %s, want 201", code, body)
	}
}

// state is the part of GET /api/state the tests read.
type state struct {
	Feed      map[string]any `json:"feed"`
	Global    *usage         `json:"global"`
	Workflows []struct {
		Name    string `json:"name"`
		Workers int    `json:"workers"`
		Pending int    `json:"pending"`
		Running int    `json:"running"`
		Waiting int    `json:"waiting"`
		Held    int    `json:"held"`
		Limit   *usage `json:"limit"`
	} `json:"workflows"`
}

// stateWhen polls GET /api/state until ok holds for it, and returns it.
func (ts *testServer) stateWhen(t *testing.T, ok func(state) bool) state {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var st state
		ts.want(t, http.StatusOK, http.MethodGet, "/api/state", nil, &st)
		if ok(st) {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("the state never got there; last %+v", st)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

type usage struct {
	Tries    int       `json:"tries"`
	Per      string    `json:"per"`
	Used     int       `json:"used"`
	ResetsAt time.Time `json:"resets_at"`
}

func TestLimitHoldsTheThirdRunUntilTheWindowEnds(t *testing.T) {
	def := flowDef("demo", okStep)
	def.Limit = config.Limit{Tries: 2, Per: time.Hour}
	ts := start(t, config.Config{Workflows: []config.Workflow{def}})
	for _, key := range []string{"a", "b", "c"} {
		ts.startRun(t, "demo", key)
	}
	ts.waitRun(t, "demo.a", hasStatus(workflow.StatusCompleted))
	ts.waitRun(t, "demo.b", hasStatus(workflow.StatusCompleted))
	held := ts.waitRun(t, "demo.c", func(in workflow.Info) bool { return in.Held != "" })
	if held.Status != workflow.StatusWaiting || held.Held != "limit demo: 2 tries per 1h" ||
		!held.WakeAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("demo.c = %s held %q until %v, want waiting, held by the demo limit until %v",
			held.Status, held.Held, held.WakeAt, t0.Add(time.Hour))
	}

	// The state counts what the hub has seen, a moment after the run file.
	st := ts.stateWhen(
		t,
		func(st state) bool { return len(st.Workflows) == 1 && st.Workflows[0].Held == 1 },
	)
	if len(st.Workflows) != 1 {
		t.Fatalf("state workflows = %+v, want demo alone", st.Workflows)
	}
	row := st.Workflows[0]
	if row.Name != "demo" || row.Workers != 1 || row.Held != 1 || row.Waiting != 0 ||
		row.Pending != 0 || row.Running != 0 {
		t.Errorf("state row = %+v, want demo with 1 worker and 1 held run", row)
	}
	if row.Limit == nil || row.Limit.Tries != 2 || row.Limit.Per != "1h" || row.Limit.Used != 2 ||
		!row.Limit.ResetsAt.Equal(t0.Add(time.Hour)) {
		t.Errorf(
			"state limit = %+v, want 2 of 2 tries per 1h used, resetting at %v",
			row.Limit,
			t0.Add(time.Hour),
		)
	}
	if st.Global != nil {
		t.Errorf("state global = %+v, want null with no global limit", st.Global)
	}
	if st.Feed == nil || st.Feed["after"] != "" || st.Feed["gap"] != false ||
		st.Feed["error"] != "" {
		t.Errorf("state feed = %v, want the zero feed", st.Feed)
	}

	ts.clock.Add(time.Hour)
	ts.waitRun(t, "demo.c", hasStatus(workflow.StatusCompleted))
}

// TestNoGoroutineLeft runs a server with held waits through shutdown and
// checks every goroutine it started has ended.
func TestNoGoroutineLeft(t *testing.T) {
	before := runtime.NumGoroutine()
	t.Run("serve", func(t *testing.T) {
		ts := start(
			t,
			config.Config{Workflows: []config.Workflow{flowDef("demo", waitStep("ack"))}},
		)
		var wg sync.WaitGroup
		for range 5 {
			ch := ts.waitAsync(t, "prefix=demo.&for=ack")
			wg.Go(func() { <-ch })
		}
		r := reply(t, ts.waitAsync(t, "prefix=demo.&for=ack&timeout=1ms"))
		if r.result.Reason != app.ReasonTimeout {
			t.Errorf("wait = %+v, want timeout", r.result)
		}
		ts.cancel()
		wg.Wait()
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

// TestWaitQueryRepeats: id and prefix may each be given more than once.
func TestWaitQueryRepeats(t *testing.T) {
	sel, err := parseWait(
		url.Values{"id": {"demo.a", "demo.b"}, "prefix": {"x.", "y."}, "for": {"ack"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(sel.IDs, ",") != "demo.a,demo.b" ||
		strings.Join(sel.Prefixes, ",") != "x.,y." ||
		sel.For != "ack" ||
		sel.Timeout != MaxWait {
		t.Errorf(
			"parseWait = %+v, want both ids, both prefixes, for ack and the longest timeout",
			sel,
		)
	}
}
