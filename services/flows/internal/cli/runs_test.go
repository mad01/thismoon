package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/buildinfo"
	"github.com/mad01/thismoon/kit/cobratest"
	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/services/flows/internal/app/apptest"
	"github.com/mad01/thismoon/services/flows/internal/client"
	"github.com/mad01/thismoon/services/flows/internal/config"
	"github.com/mad01/thismoon/services/flows/internal/server"
)

// demoFlow is the workflow the command tests run: a shell step that reads
// the run's state document and prints {"ok":true}, then the wait step ack.
// Its sandbox is off: one built by hand has no settings, and app.New
// refuses a sandboxed workflow without them.
var demoFlow = config.Workflow{
	Name:       "demo",
	Workers:    1,
	SandboxOff: true,
	Steps: []config.Step{
		{
			Name:    "work",
			Kind:    config.StepRun,
			Run:     []string{"sh", "-c", `cat >/dev/null; echo '{"ok":true}'`},
			Tries:   1,
			Timeout: 10 * time.Second,
		},
		{Name: "ack", Kind: config.StepWait},
	},
}

// flowsAPI is the real serve handler over an app with demoFlow and a new
// state dir, on a loopback port.
type flowsAPI struct {
	port   string
	cancel context.CancelFunc // ends the base context: held waits and the app's loops
}

// startAPI runs the app on a fake clock behind a loopback server whose
// base context ends at cleanup, or earlier by api.cancel. The few lines
// follow the server tests' start.
func startAPI(t *testing.T) flowsAPI {
	t.Helper()
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	cfg := config.Config{Workflows: []config.Workflow{demoFlow}}
	a, err := app.New(
		cfg,
		t.TempDir(),
		apptest.NewClock(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		a.Run(ctx)
	}()
	srv := httptest.NewUnstartedServer(server.New(a, buildinfo.Info{}).Handler())
	srv.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	srv.Start()
	t.Cleanup(func() {
		cancel()
		srv.Close()
		<-ran
	})
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return flowsAPI{port: u.Port(), cancel: cancel}
}

// run runs one flows command against api and returns its trimmed stdout
// and stderr.
func (api flowsAPI) run(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	return runFlows(t, "", append(args, "--port", api.port)...)
}

// mustRun runs one flows command against api and fails the test on an
// error.
func (api flowsAPI) mustRun(t *testing.T, args ...string) string {
	t.Helper()
	out, errOut, err := api.run(t, args...)
	if err != nil {
		t.Fatalf("flows %s: %v (stderr %q)", strings.Join(args, " "), err, errOut)
	}
	return out
}

// startWaiting starts the demo run key and returns its id once the run
// waits on ack.
func (api flowsAPI) startWaiting(t *testing.T, key string) string {
	t.Helper()
	id := api.mustRun(t, "start", "demo", key)
	if r := api.wait(t, id, "--for", "ack", "--timeout", "10s"); r.Reason != "waiting" {
		t.Fatalf("run %s never waited on ack: %+v", id, r)
	}
	return id
}

// wait runs flows wait with args and decodes what it printed.
func (api flowsAPI) wait(t *testing.T, args ...string) client.WaitResult {
	t.Helper()
	var r client.WaitResult
	decode(t, api.mustRun(t, append([]string{"wait"}, args...)...), &r)
	return r
}

// get runs flows get id and decodes what it printed.
func (api flowsAPI) get(t *testing.T, id string) workflow.Info {
	t.Helper()
	var in workflow.Info
	decode(t, api.mustRun(t, "get", id), &in)
	return in
}

// runFlows runs one flows command with fresh flags and stdin, and returns
// its trimmed stdout and stderr.
func runFlows(t *testing.T, stdin string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cobratest.ResetFlags(t, rootCmd)
	var out, errOut bytes.Buffer
	rootCmd.SetIn(strings.NewReader(stdin))
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&errOut)
	rootCmd.SetArgs(args)
	t.Cleanup(func() {
		rootCmd.SetIn(nil)
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		rootCmd.SetArgs(nil)
	})
	err = rootCmd.Execute()
	return strings.TrimSpace(out.String()), strings.TrimSpace(errOut.String()), err
}

func decode(t *testing.T, data string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(data), v); err != nil {
		t.Fatalf("decode %q: %v", data, err)
	}
}

// freePort returns a loopback port nothing listens on.
func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// TestStartPrintsOnlyTheID: start prints the run id and nothing else, so
// a script can capture it; a repeat prints the same id, says on stderr
// that the run exists and still exits 0. --input - reads stdin.
func TestStartPrintsOnlyTheID(t *testing.T) {
	api := startAPI(t)

	out, errOut, err := api.run(t, "start", "demo", "k1", "--input", `{"n":1}`)
	if err != nil || out != "demo.k1" || errOut != "" {
		t.Fatalf("first start = %q, stderr %q, %v; want demo.k1 alone", out, errOut, err)
	}
	out, errOut, err = api.run(t, "start", "demo", "k1", "--input", `{"n":2}`)
	if err != nil || out != "demo.k1" || !strings.Contains(errOut, "exists already") {
		t.Fatalf(
			"repeat start = %q, stderr %q, %v; want demo.k1 and a note on stderr",
			out,
			errOut,
			err,
		)
	}

	out, _, err = runFlows(t, `{"n":3}`, "start", "demo", "k2", "--input", "-", "--port", api.port)
	if err != nil || out != "demo.k2" {
		t.Fatalf("start --input - = %q, %v", out, err)
	}
	r := api.wait(t, "demo.k2", "--for", "ack", "--timeout", "10s")
	var doc struct {
		Input map[string]int `json:"input"`
	}
	if r.Run == nil {
		t.Fatalf("wait on demo.k2 = %+v, want the run", r)
	}
	decode(t, string(r.Run.Output), &doc)
	if doc.Input["n"] != 3 {
		t.Errorf("demo.k2 output %s, want the input read from stdin", r.Run.Output)
	}
}

// TestSendFinishesAWaitingRun: wait --for answers waiting once the run is
// at the wait step; send, which prints nothing, lets it go on, and a wait
// by id then answers finished with the completed run.
func TestSendFinishesAWaitingRun(t *testing.T) {
	api := startAPI(t)
	id := api.startWaiting(t, "k1")

	if out := api.mustRun(t, "send", id, "ack", `{"approved":true}`); out != "" {
		t.Errorf("send printed %q, want nothing", out)
	}
	r := api.wait(t, id, "--timeout", "10s")
	if r.Reason != "finished" || r.Run == nil || r.Run.Status != workflow.StatusCompleted {
		t.Fatalf("wait after send = %+v, want finished with the completed run", r)
	}
}

// TestSendWithNoValueSendsTrue: a send that names no value sends true.
func TestSendWithNoValueSendsTrue(t *testing.T) {
	api := startAPI(t)
	id := api.startWaiting(t, "k1")
	api.mustRun(t, "send", id, "ack")
	api.wait(t, id, "--timeout", "10s")
	var doc struct {
		Steps map[string]json.RawMessage `json:"steps"`
	}
	decode(t, string(api.get(t, id).Output), &doc)
	if got := string(doc.Steps["ack"]); got != "true" {
		t.Errorf("the ack step's result = %s, want true", got)
	}
}

// TestWaitTimesOutWithExitZero: a wait no run answers prints the timeout
// and exits 0; 0s looks once.
func TestWaitTimesOutWithExitZero(t *testing.T) {
	api := startAPI(t)
	for _, timeout := range []string{"50ms", "0s"} {
		r := api.wait(t, "--prefix", "demo.", "--for", "ack", "--timeout", timeout)
		if r.Reason != "timeout" || r.Run != nil {
			t.Errorf("wait --timeout %s with no run = %+v, want timeout and no run", timeout, r)
		}
	}
}

// TestCancelThenGet: cancel prints nothing, and get shows the run
// cancelled with the reason as its error.
func TestCancelThenGet(t *testing.T) {
	api := startAPI(t)
	id := api.startWaiting(t, "k1")
	if out := api.mustRun(t, "cancel", id, "--reason", "not needed"); out != "" {
		t.Errorf("cancel printed %q, want nothing", out)
	}
	in := api.get(t, id)
	if in.ID != id || in.Status != workflow.StatusCancelled || in.Error != "not needed" {
		t.Errorf("get after cancel = %+v, want %s cancelled with error %q", in, id, "not needed")
	}
}

// TestList: the table has a header and a row per run with the wait it
// waits on; filters pass through; -o json prints the array.
func TestList(t *testing.T) {
	api := startAPI(t)
	api.startWaiting(t, "k1")
	api.startWaiting(t, "k2")
	api.mustRun(t, "cancel", "demo.k2")

	table := api.mustRun(t, "list")
	lines := strings.Split(table, "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "ID") {
		t.Fatalf("list = %q, want a header and two rows", table)
	}
	for i, want := range [][]string{{"demo.k1", "waiting", "ack"}, {"demo.k2", "cancelled", "-"}} {
		if fields := strings.Fields(lines[i+1]); len(fields) < 3 ||
			fields[0] != want[0] || fields[1] != want[1] || fields[2] != want[2] {
			t.Errorf("list row %d = %q, want it to start %v", i+1, lines[i+1], want)
		}
	}

	if got := api.mustRun(t, "list", "--status", "waiting"); strings.Contains(got, "demo.k2") ||
		!strings.Contains(got, "demo.k1") {
		t.Errorf("list --status waiting = %q, want demo.k1 alone", got)
	}
	if got := api.mustRun(t, "list", "--prefix", "demo.k3"); got != "no runs" {
		t.Errorf("list --prefix demo.k3 = %q, want no runs", got)
	}

	var runs []workflow.Info
	decode(t, api.mustRun(t, "list", "-o", "json", "--workflow", "demo", "--limit", "1"), &runs)
	if len(runs) != 1 || runs[0].ID != "demo.k1" {
		t.Errorf("list -o json --limit 1 = %+v, want the oldest run, demo.k1", runs)
	}
	decode(t, api.mustRun(t, "list", "-o", "json", "--prefix", "demo.k3"), &runs)
	if runs == nil || len(runs) != 0 {
		t.Errorf("list -o json with no run = %#v, want []", runs)
	}
}

// TestStatus: the summary has the feed and limit lines and a row per
// workflow with its counts; -o json prints serve's object.
func TestStatus(t *testing.T) {
	api := startAPI(t)
	api.startWaiting(t, "k1")

	out := api.mustRun(t, "status")
	for _, want := range []string{"feed:   not read yet", "limit:  none", "WORKFLOW"} {
		if !strings.Contains(out, want) {
			t.Errorf("status = %q, lacks %q", out, want)
		}
	}
	var row []string
	for line := range strings.Lines(out) {
		if f := strings.Fields(line); len(f) > 0 && f[0] == "demo" {
			row = f
		}
	}
	// demo, workers, pending, running, waiting, held, next (no schedule), limit, sandbox
	if want := []string{"demo", "1", "0", "0", "1", "0", "-", "none", "OFF"}; strings.Join(
		row,
		" ",
	) !=
		strings.Join(
			want,
			" ",
		) {
		t.Errorf("status demo row = %v, want %v", row, want)
	}

	var st map[string]json.RawMessage
	decode(t, api.mustRun(t, "status", "-o", "json"), &st)
	for _, key := range []string{"feed", "global", "workflows"} {
		if _, ok := st[key]; !ok {
			t.Errorf("status -o json = %v, lacks %q", st, key)
		}
	}
}

// TestStatusShowsSchedules: NEXT is the next firing, "-" with no schedule
// and "starting" before the first look; a line under the table says why
// the newest firing has no run, and how many firings were dropped.
func TestStatusShowsSchedules(t *testing.T) {
	last := time.Date(2026, 12, 12, 6, 30, 0, 0, time.UTC)
	next := last.Add(15 * time.Minute)
	sched := func(edit func(*client.ScheduleState)) *client.ScheduleState {
		s := &client.ScheduleState{
			Spec: "every 15m", Overlap: "wait", Next: next, Last: last,
			Run: "x.at-2026-12-12-0630z",
		}
		if edit != nil {
			edit(s)
		}
		return s
	}
	st := client.State{Workflows: []client.WorkflowState{
		{Name: "plain"},
		{Name: "fresh", Schedule: &client.ScheduleState{Spec: "daily 07:30", Overlap: "wait"}},
		{Name: "ontime", Schedule: sched(nil)},
		{Name: "blocked", Schedule: sched(func(s *client.ScheduleState) {
			s.Skipped, s.BlockedBy, s.Dropped = app.SkipWaiting, "blocked.at-2026-12-12-0615z", 2
		})},
		{
			Name:     "old",
			Schedule: sched(func(s *client.ScheduleState) { s.Skipped = app.SkipTooOld }),
		},
		{
			Name:     "broken",
			Schedule: sched(func(s *client.ScheduleState) { s.Error = "read: fault" }),
		},
		{Name: "dropped", Schedule: sched(func(s *client.ScheduleState) { s.Dropped = 1 })},
	}}
	var buf strings.Builder
	if err := writeState(&buf, st); err != nil {
		t.Fatal(err)
	}
	out := buf.String()

	rows := map[string]string{}
	for line := range strings.Lines(out) {
		if f := strings.Fields(line); len(f) > 6 && f[1] == "0" {
			rows[f[0]] = strings.Join(f[6:len(f)-2], " ") // the NEXT cell, before LIMIT and SANDBOX
		}
	}
	for name, want := range map[string]string{
		"plain": "-", "fresh": "starting", "ontime": stamp(next), "blocked": stamp(next),
	} {
		if rows[name] != want {
			t.Errorf("status NEXT of %s = %q, want %q:\n%s", name, rows[name], want, out)
		}
	}

	firing := "the firing at " + stamp(last)
	for _, want := range []string{
		"blocked: " + firing + " waits for blocked.at-2026-12-12-0615z; " +
			"2 firings waited and never started since serve started\n",
		"old: " + firing + " is older than prune_after, so it does not start\n",
		"broken: " + firing + " did not start: read: fault\n",
		"dropped: 1 firing waited and never started since serve started\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	for _, name := range []string{"plain", "fresh", "ontime"} {
		if strings.Contains(out, name+": ") {
			t.Errorf("status has a schedule line for %s, which has nothing to say:\n%s", name, out)
		}
	}
}

// TestStatusShowsTheSandbox: SANDBOX is the mode, OFF in capitals, and "-"
// from a serve that predates it; a line under the table warns of each
// workflow that is off and lists what each grant adds. The default reach
// has no line.
func TestStatusShowsTheSandbox(t *testing.T) {
	none := []string{}
	st := client.State{Workflows: []client.WorkflowState{
		{Name: "plain", Sandbox: client.SandboxState{Mode: "default", Label: "flows.plain"}},
		{Name: "fetch", Sandbox: client.SandboxState{
			Mode: "granted", Label: "flows.fetch", Hosts: []string{"api.example.com", "*.example.org"},
			Reads: none, Writes: []string{"/data/demo/out"},
		}},
		{Name: "legacy", Sandbox: client.SandboxState{Mode: "off"}},
		{Name: "older"},
	}}
	var buf strings.Builder
	if err := writeState(&buf, st); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	cells := map[string]string{}
	for line := range strings.Lines(out) {
		if f := strings.Fields(line); len(f) == 9 {
			cells[f[0]] = f[8]
		}
	}
	for name, want := range map[string]string{
		"WORKFLOW": "SANDBOX", "plain": "default", "fetch": "granted", "legacy": "OFF", "older": "-",
	} {
		if cells[name] != want {
			t.Errorf("status SANDBOX of %s = %q, want %q:\n%s", name, cells[name], want, out)
		}
	}
	for _, want := range []string{
		"fetch: grant adds hosts api.example.com, *.example.org; writes /data/demo/out\n",
		"legacy: WARNING: sandbox off, so its steps run with all the access of the user serve runs as\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	for _, name := range []string{"plain", "older"} {
		if strings.Contains(out, name+": ") {
			t.Errorf("status has a line for %s, whose sandbox has nothing to say:\n%s", name, out)
		}
	}
}

// TestStatusShowsThePipeline: a second table gives each workflow a line
// per item: what starts it, each kind it emits and each workflow that kind
// reaches; a wake shows on the emitter's row only. With no workflow in a
// pipeline the table is left out.
func TestStatusShowsThePipeline(t *testing.T) {
	st := client.State{Workflows: []client.WorkflowState{
		{
			Name:     "build",
			StartsOn: client.StartsOn{Kinds: []string{"demo.push"}},
			Emits:    client.Emits{Completed: "demo.built", Failed: "demo.build-failed"},
			Consumers: []client.Consumer{
				{Kind: "demo.build-failed", Workflow: "report", Via: "wake"},
				{Kind: "demo.built", Workflow: "lint", Via: "on"},
				{Kind: "demo.built", Workflow: "test", Via: "on"},
			},
		},
		{
			Name:     "report",
			StartsOn: client.StartsOn{Kinds: []string{"demo.push"}, Schedule: "daily 07:30"},
			WakesOn:  []string{"demo.build-failed"},
			Emits:    client.Emits{Completed: "demo.reported"},
		},
		{Name: "plain"},
	}}
	var buf strings.Builder
	if err := writeState(&buf, st); err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(buf.String(), "\n\n")
	if !ok {
		t.Fatalf("status has no pipeline table after a blank line:\n%s", buf.String())
	}
	var got []string
	for line := range strings.Lines(table) {
		got = append(got, strings.Join(strings.Fields(line), " "))
	}
	want := []string{
		"WORKFLOW STARTS ON EMITS STARTS NEXT",
		"build demo.push demo.built lint",
		"test",
		"demo.build-failed (failed) report (wake)",
		"report demo.push demo.reported -",
		"daily 07:30",
		"plain by hand - -",
	}
	if !slices.Equal(got, want) {
		t.Errorf(
			"status pipeline =\n%s\nwant\n%s",
			strings.Join(got, "\n"),
			strings.Join(want, "\n"),
		)
	}
	for line := range strings.Lines(table) {
		line = strings.TrimSuffix(line, "\n")
		if len(line) > 80 || strings.TrimRight(line, " ") != line {
			t.Errorf("pipeline line %q is over 80 columns or ends in blanks", line)
		}
	}

	buf.Reset()
	if err := writeState(&buf, client.State{Workflows: []client.WorkflowState{{Name: "plain"}}}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "STARTS ON") {
		t.Errorf("status with no pipeline shows the table:\n%s", buf.String())
	}
}

// TestRefusals: each failure exits 1 with a message that names it, and a
// bad argument fails before any request: those cases run against a port
// nothing listens on, where a request would fail with "not reachable".
func TestRefusals(t *testing.T) {
	api := startAPI(t)
	id := api.startWaiting(t, "done")
	api.mustRun(t, "send", id, "ack")
	api.wait(t, id, "--timeout", "10s")
	closed := freePort(t)

	tests := []struct {
		name string
		port string
		args []string
		says []string
	}{
		{
			"unknown workflow",
			api.port,
			[]string{"start", "nope", "k1"},
			[]string{`unknown workflow "nope"`},
		},
		{"bad key", api.port, []string{"start", "demo", "K 1"}, []string{"bad input", `key "K 1"`}},
		{"not found", api.port, []string{"get", "demo.k9"}, []string{"not found", "demo.k9"}},
		{"send to a finished run", api.port, []string{"send", id, "ack"}, []string{"finished"}},
		{"cancel a completed run", api.port, []string{"cancel", id}, []string{"finished"}},
		{
			"bad list status",
			api.port,
			[]string{"list", "--status", "done"},
			[]string{`status "done"`},
		},
		{
			"wait on a missing step",
			api.port,
			[]string{"wait", id, "--for", "nack"},
			[]string{`"nack"`},
		},
		{
			"wait on a run that does not exist",
			api.port,
			[]string{"wait", "demo.k9", "--timeout", "30m"},
			[]string{"not found", "run demo.k9", "by prefix"},
		},
		{
			"send to a name that is no wait step",
			api.port,
			[]string{"send", "demo.k9", "nack"},
			[]string{`workflow demo has no wait step "nack"; its wait steps: ack`},
		},
		{
			"not running",
			closed,
			[]string{"status"},
			[]string{"not reachable", "flows serve", "flows doctor"},
		},
		{
			"bad input json",
			closed,
			[]string{"start", "demo", "k1", "--input", "{bad"},
			[]string{"--input is not valid JSON"},
		},
		{
			"bare word input",
			closed,
			[]string{"start", "demo", "k1", "--input", "hello"},
			[]string{"keeps its quotes"},
		},
		{
			"bad value json",
			closed,
			[]string{"send", "demo.k1", "ack", "yes"},
			[]string{"the value is not valid JSON"},
		},
		{
			"missing key",
			closed,
			[]string{"start", "demo"},
			[]string{"usage: flows start <workflow> <key>"},
		},
		{
			"missing name",
			closed,
			[]string{"send", "demo.k1"},
			[]string{"usage: flows send <id> <name>"},
		},
		{"missing id", closed, []string{"get"}, []string{"usage: flows get <id>"}},
		{
			"wait selects nothing",
			closed,
			[]string{"wait", "--for", "ack"},
			[]string{"needs a run id or --prefix"},
		},
		{"bad output", closed, []string{"list", "-o", "yaml"}, []string{"-o takes text or json"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, _, err := runFlows(t, "", append(tc.args, "--port", tc.port)...)
			if err == nil {
				t.Fatalf("flows %v succeeded with %q, want an error", tc.args, out)
			}
			if code := ExitCode(err); code != 1 {
				t.Errorf("flows %v exit code %d, want 1", tc.args, code)
			}
			for _, w := range tc.says {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("flows %v error %q lacks %q", tc.args, err, w)
				}
			}
			if strings.HasPrefix(err.Error(), "flows: ") {
				t.Errorf("error %q repeats the prefix main prints", err)
			}
		})
	}
}

// TestWaitAtShutdownExitsToRetry: a wait serve ends as it shuts down
// exits with exitWaitAgain, not 1, so a script loop can ask again.
func TestWaitAtShutdownExitsToRetry(t *testing.T) {
	api := startAPI(t)
	api.cancel()
	_, _, err := api.run(t, "wait", "--prefix", "demo.", "--for", "ack", "--timeout", "10s")
	if !errors.Is(err, client.ErrShutdown) {
		t.Fatalf("wait at shutdown = %v, want client.ErrShutdown", err)
	}
	if code := ExitCode(err); code != exitWaitAgain {
		t.Errorf("wait at shutdown exit code %d, want %d", code, exitWaitAgain)
	}
}

// TestWaitNotReachableExitsToRetry: a wait that does not reach serve, as
// while serve starts again after a crash, exits with exitWaitAgain, so a
// script loop asks again; every other command exits 1 there.
func TestWaitNotReachableExitsToRetry(t *testing.T) {
	closed := freePort(t)
	_, _, err := runFlows(t, "", "wait", "demo.k1", "--timeout", "10s", "--port", closed)
	if !errors.Is(err, client.ErrUnreachable) || !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("wait with serve down = %v, want client.ErrUnreachable", err)
	}
	if code := ExitCode(err); code != exitWaitAgain {
		t.Errorf("wait with serve down exit code %d, want %d", code, exitWaitAgain)
	}
	_, _, err = runFlows(t, "", "get", "demo.k1", "--port", closed)
	if code := ExitCode(err); err == nil || code != 1 {
		t.Errorf("get with serve down = %v, exit code %d, want an error and 1", err, code)
	}
}
