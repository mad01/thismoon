package flow_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/config"
	"github.com/mad01/thismoon/services/flows/internal/flow"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

const runID = "demo.k1"

// clock is a settable clock, safe to read from an advance's goroutine.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// newEngine returns an Engine over a FileStore in dir that runs def.
func newEngine(
	t *testing.T, dir string, c *clock, def config.Workflow, finish flow.Finish,
) *workflow.Engine {
	t.Helper()
	store, err := workflow.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := workflow.New(store, workflow.Config{Now: c.Now})
	if err := e.Register(def.Name, flow.New(def, flow.Config{Finish: finish})); err != nil {
		t.Fatal(err)
	}
	return e
}

// startRun starts a run of def with input on a new Engine, and returns
// the Engine and its clock.
func startRun(t *testing.T, def config.Workflow, input any) (*workflow.Engine, *clock) {
	t.Helper()
	c := &clock{now: t0}
	e := newEngine(t, t.TempDir(), c, def, flow.Finish{})
	if ok, err := e.Start(def.Name, runID, input); err != nil || !ok {
		t.Fatalf("Start = %v, %v, want true, nil", ok, err)
	}
	return e, c
}

// demo is a workflow with steps and its sandbox off: a workflow built by
// hand has no settings to start a step under (TestSandboxedSteps has the
// sandboxed ones).
func demo(steps ...config.Step) config.Workflow {
	return config.Workflow{Name: "demo", Workers: 1, SandboxOff: true, Steps: steps}
}

// sh is a run step that runs script with sh, with args as $1 and on. It
// is tried once.
func sh(name, script string, args ...string) config.Step {
	return config.Step{
		Name:    name,
		Kind:    config.StepRun,
		Run:     append([]string{"sh", "-c", script, "sh"}, args...),
		Tries:   1,
		Timeout: 10 * time.Second,
	}
}

func wait(name string, limit time.Duration) config.Step {
	return config.Step{Name: name, Kind: config.StepWait, Wait: limit}
}

func tick(t *testing.T, e *workflow.Engine) {
	t.Helper()
	if _, err := e.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
}

func info(t *testing.T, e *workflow.Engine) workflow.Info {
	t.Helper()
	in, ok, err := e.Find(runID)
	if err != nil || !ok {
		t.Fatalf("Find = %v, %v, want true, nil", ok, err)
	}
	return in
}

func wantStatus(t *testing.T, e *workflow.Engine, want workflow.Status) workflow.Info {
	t.Helper()
	in := info(t, e)
	if in.Status != want {
		t.Fatalf("status = %q (error %q), want %q", in.Status, in.Error, want)
	}
	return in
}

// output decodes the run's state document from its output.
func output(t *testing.T, e *workflow.Engine) flow.State {
	t.Helper()
	var s flow.State
	if err := json.Unmarshal(info(t, e).Output, &s); err != nil {
		t.Fatalf("decode output: %v", err)
	}
	return s
}

// sameJSON fails the test when got and want are not the same JSON value.
func sameJSON(t *testing.T, what string, got json.RawMessage, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("%s: decode %q: %v", what, got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("%s: decode want %q: %v", what, want, err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("%s = %s, want %s", what, got, want)
	}
}

// lines counts the lines in the file at path; a missing file has none.
func lines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

// countScript appends a line to the file $1 on each try, then runs rest.
func countScript(rest string) string { return `echo x >> "$1"; ` + rest }

func TestStepReadsEarlierResults(t *testing.T) {
	def := demo(
		sh("first", `echo '{"n":1}'`),
		sh("second", "cat"),
	)
	e, _ := startRun(t, def, map[string]int{"x": 1})
	tick(t, e)
	wantStatus(t, e, workflow.StatusCompleted)

	out := output(t, e)
	if out.Run != runID || out.Workflow != "demo" {
		t.Errorf("output run, workflow = %q, %q, want %q, demo", out.Run, out.Workflow, runID)
	}
	sameJSON(t, "input", out.Input, `{"x":1}`)
	sameJSON(t, "steps.first", out.Steps["first"], `{"n":1}`)
	sameJSON(t, "steps.second (its stdin)", out.Steps["second"],
		`{"run":"demo.k1","workflow":"demo","input":{"x":1},"steps":{"first":{"n":1}},`+
			`"shape":"`+flow.ShapeOf(def).Hash+`"}`)
}

func TestResult(t *testing.T) {
	cases := []struct {
		name   string
		script string
		want   string
	}{
		{"json object", `printf '{"a": [1, 2]}'`, `{"a":[1,2]}`},
		{"json number", `echo 42`, `42`},
		{"text", `printf hello`, `"hello"`},
		{"text with newline", `echo hello`, `"hello"`},
		{"two lines", `printf 'a\nb\n'`, `"a\nb"`},
		{"nothing", `true`, `""`},
		{
			"at the cap",
			`head -c 65536 /dev/zero | tr '\0' a`,
			strconv.Quote(strings.Repeat("a", flow.MaxResult)),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := startRun(t, demo(sh("s", tc.script)), nil)
			tick(t, e)
			wantStatus(t, e, workflow.StatusCompleted)
			sameJSON(t, "steps.s", output(t, e).Steps["s"], tc.want)
		})
	}
}

func TestFailedTry(t *testing.T) {
	cases := []struct {
		name string
		step config.Step
		want []string
	}{
		{
			"exit code and stderr",
			sh("s", `echo first >&2; echo boom >&2; exit 3`),
			[]string{`step "s" failed`, "exit code 3", "stderr: first\nboom"},
		},
		{
			"stderr tail",
			sh("s", `head -c 5000 /dev/zero | tr '\0' a >&2; echo end >&2; exit 1`),
			[]string{"exit code 1", "stderr: ...aaa", "aaaend"},
		},
		{
			"output over the cap",
			sh("s", `head -c 65537 /dev/zero | tr '\0' a`),
			[]string{"stdout is more than 64 KB"},
		},
		{
			"no such command",
			config.Step{
				Name:  "s",
				Kind:  config.StepRun,
				Run:   []string{"./no-such-command"},
				Tries: 1,
			},
			[]string{`step "s" failed`, "no-such-command"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := startRun(t, demo(tc.step), nil)
			tick(t, e)
			in := wantStatus(t, e, workflow.StatusFailed)
			for _, want := range tc.want {
				if !strings.Contains(in.Error, want) {
					t.Errorf("error %q does not hold %q", in.Error, want)
				}
			}
		})
	}
	t.Run("stderr tail is capped", func(t *testing.T) {
		e, _ := startRun(t, demo(sh("s", `head -c 5000 /dev/zero | tr '\0' a >&2; exit 1`)), nil)
		tick(t, e)
		if n := strings.Count(wantStatus(t, e, workflow.StatusFailed).Error, "a"); n > flow.StderrTail+10 {
			t.Errorf("error holds %d bytes of stderr, want at most about %d", n, flow.StderrTail)
		}
	})
}

// TestEnvAndHome: a step gets the service's environment plus the three
// FLOWS_ variables, a leading ~ is the home directory, and the step runs
// in the home directory, whatever directory the service runs in.
func TestEnvAndHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("FLOWS_TEST_VALUE", "from-service")
	t.Chdir(t.TempDir())
	script := filepath.Join(home, "bin", "env.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
		t.Fatal(err)
	}
	body := "#!/bin/sh\nprintf '%s|%s|%s|%s|%s|%s|%s' " +
		"\"$FLOWS_RUN\" \"$FLOWS_STEP\" \"$FLOWS_TRY\" \"$FLOWS_TEST_VALUE\" \"$1\" " +
		"\"$(pwd -P)\" \"$PWD\"\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	step := config.Step{
		Name: "env", Kind: config.StepRun, Run: []string{"~/bin/env.sh", "~/x"},
		Tries: 1, Timeout: 10 * time.Second,
	}
	e, _ := startRun(t, demo(step), nil)
	tick(t, e)
	wantStatus(t, e, workflow.StatusCompleted)
	physical, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	want := strconv.Quote(strings.Join(
		[]string{runID, "env", "1", "from-service", home + "/x", physical, home}, "|"))
	sameJSON(t, "steps.env", output(t, e).Steps["env"], want)
}

// TestOverTheCapIsFinal: a step that exits 0 with more than MaxResult on
// stdout fails for good on its first try: another try would run its side
// effects again to the same end.
func TestOverTheCapIsFinal(t *testing.T) {
	count := filepath.Join(t.TempDir(), "count")
	s := sh("s", countScript(`head -c 65537 /dev/zero | tr '\0' a`), count)
	s.Tries, s.Backoff = 3, []time.Duration{time.Minute}
	e, _ := startRun(t, demo(s), nil)
	tick(t, e)
	in := wantStatus(t, e, workflow.StatusFailed)
	if !strings.Contains(in.Error, "stdout is more than 64 KB") {
		t.Errorf("error %q does not say why", in.Error)
	}
	if n := lines(t, count); n != 1 {
		t.Errorf("the step ran %d times, want 1", n)
	}
}

// TestTryNumberCountsRetries: FLOWS_TRY is the number of the try under way,
// so a retry sees 2.
func TestTryNumberCountsRetries(t *testing.T) {
	s := sh("s", `if [ "$FLOWS_TRY" = 1 ]; then exit 1; fi; printf 'try %s' "$FLOWS_TRY"`)
	s.Tries, s.Backoff = 2, []time.Duration{time.Minute}
	e, c := startRun(t, demo(s), nil)
	tick(t, e)
	wantStatus(t, e, workflow.StatusWaiting)
	c.Add(time.Minute)
	tick(t, e)
	wantStatus(t, e, workflow.StatusCompleted)
	sameJSON(t, "steps.s", output(t, e).Steps["s"], `"try 2"`)
}

func TestRetryAfterBackoffThenFail(t *testing.T) {
	count := filepath.Join(t.TempDir(), "count")
	s := sh("s", countScript(`echo "boom $(grep -c . "$1")" >&2; exit 3`), count)
	s.Tries, s.Backoff = 3, []time.Duration{time.Minute, 5 * time.Minute}
	e, c := startRun(t, demo(s), nil)

	tick(t, e)
	if in := wantStatus(t, e, workflow.StatusWaiting); !in.WakeAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("wake at %v after the first failed try, want %v", in.WakeAt, t0.Add(time.Minute))
	}
	c.Add(59 * time.Second)
	tick(t, e)
	if n := lines(t, count); n != 1 {
		t.Fatalf("tries before the backoff passed = %d, want 1", n)
	}
	c.Add(time.Second)
	tick(t, e)
	if n := lines(t, count); n != 2 {
		t.Fatalf("tries once the backoff passed = %d, want 2", n)
	}
	wantStatus(t, e, workflow.StatusWaiting)
	c.Add(5 * time.Minute)
	tick(t, e)
	in := wantStatus(t, e, workflow.StatusFailed)
	if n := lines(t, count); n != 3 {
		t.Errorf("tries = %d, want 3", n)
	}
	if !strings.Contains(in.Error, "exit code 3") || !strings.Contains(in.Error, "boom 3") {
		t.Errorf("error %q does not hold the exit code and the last stderr", in.Error)
	}
}

// pidIn waits for the file at path to hold a process id, and returns it.
func pidIn(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(path)
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			return pid
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("no process id in %s", path)
	return 0
}

// wantGone fails the test unless the process pid ends soon.
func wantGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Errorf("process %d still runs; its group was not killed", pid)
}

// orphanScript starts a child that would outlive the shell, writes the
// child's pid to $2, and waits for it.
const orphanScript = `sleep 30 & echo $! > "$2"; wait`

func TestTimeoutKillsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	s := sh("s", countScript(orphanScript), filepath.Join(dir, "count"), filepath.Join(dir, "pid"))
	s.Timeout = 250 * time.Millisecond
	e, _ := startRun(t, demo(s), nil)
	tick(t, e)
	in := wantStatus(t, e, workflow.StatusFailed)
	if !strings.Contains(in.Error, "timed out after 250ms") {
		t.Errorf("error %q does not say the try timed out", in.Error)
	}
	wantGone(t, pidIn(t, filepath.Join(dir, "pid")))
}

func TestShutdownIsNoFailedTry(t *testing.T) {
	dir := t.TempDir()
	count, pidFile := filepath.Join(dir, "count"), filepath.Join(dir, "pid")
	// The first try blocks until it is killed; the second prints its result.
	script := countScript(
		`if [ "$(grep -c . "$1")" -eq 1 ]; then ` + orphanScript + `; fi; echo '"done"'`,
	)
	e, _ := startRun(t, demo(sh("s", script, count, pidFile)), nil)

	ctx, cancel := context.WithCancel(context.Background())
	type result struct {
		status workflow.Status
		err    error
	}
	done := make(chan result, 1)
	go func() {
		status, err := e.Advance(ctx, runID)
		done <- result{status, err}
	}()
	pid := pidIn(t, pidFile)
	cancel()
	got := <-done
	if got.err == nil || got.status != workflow.StatusRunning {
		t.Fatalf("Advance after shutdown = %q, %v, want running and an error", got.status, got.err)
	}
	wantGone(t, pid)
	wantStatus(t, e, workflow.StatusRunning)

	if status, err := e.Advance(context.Background(), runID); err != nil ||
		status != workflow.StatusCompleted {
		t.Fatalf(
			"Advance after restart = %q, %v, want completed: the shutdown counted as a try",
			status,
			err,
		)
	}
	if n := lines(t, count); n != 2 {
		t.Errorf("tries = %d, want 2", n)
	}
	sameJSON(t, "steps.s", output(t, e).Steps["s"], `"done"`)
}

func TestWaitStep(t *testing.T) {
	def := demo(wait("ack", 0), sh("after", "cat"))
	e, _ := startRun(t, def, map[string]string{"pr": "1"})
	tick(t, e)
	if in := wantStatus(t, e, workflow.StatusWaiting); in.Wait != "ack" || !in.WakeAt.IsZero() {
		t.Fatalf("waiting on %q until %v, want ack with no limit", in.Wait, in.WakeAt)
	}
	sameJSON(t, "input while waiting", output(t, e).Input, `{"pr":"1"}`)

	if err := e.Resume(runID, "ack", map[string]bool{"ok": true}); err != nil {
		t.Fatal(err)
	}
	tick(t, e)
	wantStatus(t, e, workflow.StatusCompleted)
	out := output(t, e)
	sameJSON(t, "steps.ack", out.Steps["ack"], `{"ok":true}`)
	sameJSON(t, "steps.after", out.Steps["after"],
		`{"run":"demo.k1","workflow":"demo","input":{"pr":"1"},"steps":{"ack":{"ok":true}},`+
			`"shape":"`+flow.ShapeOf(def).Hash+`"}`)
}

func TestWaitLimitPasses(t *testing.T) {
	e, c := startRun(t, demo(wait("ack", time.Hour), sh("after", `cat >/dev/null; echo done`)), nil)
	tick(t, e)
	if in := wantStatus(t, e, workflow.StatusWaiting); !in.WakeAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("wake at %v, want %v", in.WakeAt, t0.Add(time.Hour))
	}
	c.Add(time.Hour)
	tick(t, e)
	wantStatus(t, e, workflow.StatusCompleted)
	out := output(t, e)
	sameJSON(t, "steps.ack", out.Steps["ack"], flow.WaitTimedOut)
	sameJSON(t, "steps.after", out.Steps["after"], `"done"`)
}

func TestRestartRunsNoFinishedStepAgain(t *testing.T) {
	dir, count := t.TempDir(), filepath.Join(t.TempDir(), "count")
	def := demo(sh("count", countScript(`echo '"counted"'`), count), wait("ack", 0))
	c := &clock{now: t0}
	first := newEngine(t, dir, c, def, flow.Finish{})
	if _, err := first.Start("demo", runID, nil); err != nil {
		t.Fatal(err)
	}
	tick(t, first)
	wantStatus(t, first, workflow.StatusWaiting)

	second := newEngine(t, dir, c, def, flow.Finish{})
	if err := second.Resume(runID, "ack", true); err != nil {
		t.Fatal(err)
	}
	tick(t, second)
	wantStatus(t, second, workflow.StatusCompleted)
	if n := lines(t, count); n != 1 {
		t.Errorf("the finished step ran %d times, want 1", n)
	}
	out := output(t, second)
	sameJSON(t, "steps.count", out.Steps["count"], `"counted"`)
	sameJSON(t, "steps.ack", out.Steps["ack"], `true`)
}

func TestFinishRunsLast(t *testing.T) {
	var (
		calls int
		got   flow.State
	)
	rec := &failRecorder{}
	finish := flow.Finish{
		Completed: func(r *workflow.Run, state flow.State) error {
			return r.Do("_last", func(context.Context) error {
				calls++
				got = state
				return nil
			})
		},
		Failed: rec.failed,
	}
	c := &clock{now: t0}
	e := newEngine(t, t.TempDir(), c, demo(sh("a", "echo 1"), sh("b", "echo 2")), finish)
	if _, err := e.Start("demo", runID, nil); err != nil {
		t.Fatal(err)
	}
	tick(t, e)
	tick(t, e)
	wantStatus(t, e, workflow.StatusCompleted)
	if calls != 1 {
		t.Fatalf("finish step ran %d times, want 1", calls)
	}
	sameJSON(t, "finish saw steps.a", got.Steps["a"], `1`)
	sameJSON(t, "finish saw steps.b", got.Steps["b"], `2`)
	if len(rec.tries) != 0 {
		t.Errorf("Failed ran %d times for a run that completed, want 0", len(rec.tries))
	}
}

// failRecorder is a Finish.Failed that runs the step _failed, tried twice
// a minute apart. Try n records the failure and state it got and returns
// errs[n-1], or nil past the end of errs.
type failRecorder struct {
	tries []flow.Failure // the failure each try got
	state flow.State     // the state the last try got
	errs  []error
}

func (f *failRecorder) failed(r *workflow.Run, state flow.State, failure flow.Failure) error {
	return r.Do("_failed", func(context.Context) error {
		f.tries = append(f.tries, failure)
		f.state = state
		if n := len(f.tries); n <= len(f.errs) {
			return f.errs[n-1]
		}
		return nil
	}, workflow.Retry{Tries: 2, Backoff: []time.Duration{time.Minute}})
}

// failingDemo is a workflow whose step b fails for good on its first try,
// after a, and before c, which counts its runs in the file count.
func failingDemo(count string) config.Workflow {
	return demo(
		sh("a", "echo 1"),
		sh("b", `echo boom >&2; exit 3`),
		sh("c", countScript(`echo 3`), count),
	)
}

// TestFailedRunsOnAFinalFailure: a declared step that fails for good runs
// Finish.Failed once, with that step's name and error and the results of
// the steps before it; then the run fails with the step's error, and no
// later step and no Completed runs.
func TestFailedRunsOnAFinalFailure(t *testing.T) {
	count := filepath.Join(t.TempDir(), "count")
	rec := &failRecorder{}
	completed := 0
	finish := flow.Finish{
		Completed: func(*workflow.Run, flow.State) error {
			completed++
			return nil
		},
		Failed: rec.failed,
	}
	e := newEngine(t, t.TempDir(), &clock{now: t0}, failingDemo(count), finish)
	if _, err := e.Start("demo", runID, nil); err != nil {
		t.Fatal(err)
	}
	tick(t, e)
	in := wantStatus(t, e, workflow.StatusFailed)
	if !strings.Contains(in.Error, `step "b" failed`) || strings.Contains(in.Error, "_failed") {
		t.Errorf("error %q, want b's error alone", in.Error)
	}
	if len(rec.tries) != 1 || rec.tries[0].Step != "b" ||
		!strings.Contains(rec.tries[0].Error, "exit code 3") ||
		!strings.Contains(rec.tries[0].Error, "boom") {
		t.Fatalf("Failed got %+v, want one call for b with its exit code and stderr", rec.tries)
	}
	if len(rec.state.Steps) != 1 {
		t.Errorf("Failed saw steps %v, want a's result alone", rec.state.Steps)
	}
	sameJSON(t, "Failed saw steps.a", rec.state.Steps["a"], `1`)
	if n := lines(t, count); n != 0 || completed != 0 {
		t.Errorf("after b failed: c ran %d times and Completed %d, want 0 and 0", n, completed)
	}
}

// TestFailedSkipsATryThatIsRetried: a failed try that a later try of the
// same step makes good runs no Finish.Failed.
func TestFailedSkipsATryThatIsRetried(t *testing.T) {
	s := sh("s", `if [ "$FLOWS_TRY" = 1 ]; then exit 1; fi; echo 2`)
	s.Tries, s.Backoff = 2, []time.Duration{time.Minute}
	rec := &failRecorder{}
	c := &clock{now: t0}
	e := newEngine(t, t.TempDir(), c, demo(s), flow.Finish{Failed: rec.failed})
	if _, err := e.Start("demo", runID, nil); err != nil {
		t.Fatal(err)
	}
	tick(t, e)
	wantStatus(t, e, workflow.StatusWaiting)
	c.Add(time.Minute)
	tick(t, e)
	wantStatus(t, e, workflow.StatusCompleted)
	if len(rec.tries) != 0 {
		t.Errorf("Failed ran %d times, want 0", len(rec.tries))
	}
}

// TestFailedIsTriedAgain: a Finish.Failed whose step fails a try leaves the
// run waiting for its next try; that advance replays the failed step from
// its record, runs no step again, and then fails the run with the step's
// error.
func TestFailedIsTriedAgain(t *testing.T) {
	dir, count := t.TempDir(), filepath.Join(t.TempDir(), "count")
	bCount := filepath.Join(t.TempDir(), "b")
	def := failingDemo(count)
	def.Steps[1] = sh("b", countScript(`exit 3`), bCount)
	rec := &failRecorder{errs: []error{errors.New("events is down")}}
	c := &clock{now: t0}
	e := newEngine(t, dir, c, def, flow.Finish{Failed: rec.failed})
	if _, err := e.Start("demo", runID, nil); err != nil {
		t.Fatal(err)
	}
	tick(t, e)
	if in := wantStatus(t, e, workflow.StatusWaiting); !in.WakeAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("wake at %v after Failed's first try, want %v", in.WakeAt, t0.Add(time.Minute))
	}

	c.Add(time.Minute)
	restarted := newEngine(t, dir, c, def, flow.Finish{Failed: rec.failed})
	tick(t, restarted)
	in := wantStatus(t, restarted, workflow.StatusFailed)
	if !strings.Contains(in.Error, `step "b" failed`) || strings.Contains(in.Error, "_failed") {
		t.Errorf("error %q, want b's error alone", in.Error)
	}
	if len(rec.tries) != 2 || rec.tries[1].Step != "b" {
		t.Errorf("Failed tries = %+v, want 2 for b", rec.tries)
	}
	if bRuns, cRuns := lines(t, bCount), lines(t, count); bRuns != 1 || cRuns != 0 {
		t.Errorf("b ran %d times and c %d, want 1 and 0", bRuns, cRuns)
	}
}

// TestFailedThatFailsForGoodFailsWithBoth: when the Finish.Failed step
// fails for good too, the run's error names both steps.
func TestFailedThatFailsForGoodFailsWithBoth(t *testing.T) {
	rec := &failRecorder{errs: []error{workflow.Fatal(errors.New("refused"))}}
	e := newEngine(t, t.TempDir(), &clock{now: t0}, failingDemo(filepath.Join(t.TempDir(), "n")),
		flow.Finish{Failed: rec.failed})
	if _, err := e.Start("demo", runID, nil); err != nil {
		t.Fatal(err)
	}
	tick(t, e)
	in := wantStatus(t, e, workflow.StatusFailed)
	for _, want := range []string{`step "b" failed`, `step "_failed" failed: refused`} {
		if !strings.Contains(in.Error, want) {
			t.Errorf("error %q does not hold %q", in.Error, want)
		}
	}
}

// TestCancelRunsNoFailed: a run cancelled while its step runs is
// cancelled, and runs no Finish.Failed.
func TestCancelRunsNoFailed(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	rec := &failRecorder{}
	e := newEngine(t, t.TempDir(), &clock{now: t0},
		demo(sh("s", countScript(orphanScript), filepath.Join(dir, "count"), pidFile)),
		flow.Finish{Failed: rec.failed})
	if _, err := e.Start("demo", runID, nil); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = e.Advance(context.Background(), runID)
	}()
	pid := pidIn(t, pidFile)
	if err := e.Cancel(runID, "stop"); err != nil {
		t.Fatal(err)
	}
	<-done
	wantGone(t, pid)
	wantStatus(t, e, workflow.StatusCancelled)
	if len(rec.tries) != 0 {
		t.Errorf("Failed ran %d times for a cancelled run, want 0", len(rec.tries))
	}
}

// TestChangedStepsFailTheRun: a run started under one declaration and
// advanced under another whose steps differ in name, order or kind fails
// on that advance, names both, and runs no command; a change to a step's
// argv, tries or timeout leaves the run going.
func TestChangedStepsFailTheRun(t *testing.T) {
	counting := func(name, count string) config.Step {
		return sh(name, countScript(`echo '"`+name+`"'`), count)
	}
	cases := []struct {
		name  string
		edit  func(count string) []config.Step // the steps the run advances under
		fails string                           // the "now" of the error; empty for a run that goes on
	}{
		{"insert", func(c string) []config.Step {
			return []config.Step{
				counting("count", c),
				counting("new", c),
				wait("ack", 0),
				counting("after", c),
			}
		}, "now run:count,run:new,wait:ack,run:after"},
		{"rename", func(c string) []config.Step {
			return []config.Step{counting("counted", c), wait("ack", 0), counting("after", c)}
		}, "now run:counted,wait:ack,run:after"},
		{"reorder", func(c string) []config.Step {
			return []config.Step{wait("ack", 0), counting("count", c), counting("after", c)}
		}, "now wait:ack,run:count,run:after"},
		{"run and wait swap kinds", func(c string) []config.Step {
			return []config.Step{counting("count", c), counting("ack", c), wait("after", 0)}
		}, "now run:count,run:ack,wait:after"},
		{"argv", func(c string) []config.Step {
			after := counting("after", c)
			after.Run = append(after.Run, "an extra arg")
			return []config.Step{counting("count", c), wait("ack", 0), after}
		}, ""},
		{"tries, backoff and timeout", func(c string) []config.Step {
			count := counting("count", c)
			count.Tries, count.Backoff, count.Timeout = 5, []time.Duration{time.Hour}, time.Minute
			return []config.Step{count, wait("ack", 0), counting("after", c)}
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, count := t.TempDir(), filepath.Join(t.TempDir(), "count")
			c := &clock{now: t0}
			before := demo(counting("count", count), wait("ack", 0), counting("after", count))
			first := newEngine(t, dir, c, before, flow.Finish{})
			if _, err := first.Start("demo", runID, nil); err != nil {
				t.Fatal(err)
			}
			tick(t, first)
			if got, want := wantStatus(t, first, workflow.StatusWaiting).Wait, "ack"; got != want {
				t.Fatalf("waits on %q, want %q", got, want)
			}
			if got, want := output(t, first).Shape, flow.ShapeOf(before).Hash; got != want {
				t.Errorf("output shape = %q, want %q", got, want)
			}

			rec := &failRecorder{}
			second := newEngine(t, dir, c, demo(tc.edit(count)...), flow.Finish{Failed: rec.failed})
			if err := second.Resume(runID, "ack", true); err != nil {
				t.Fatal(err)
			}
			tick(t, second)
			if tc.fails == "" {
				wantStatus(t, second, workflow.StatusCompleted)
				if n := lines(t, count); n != 2 {
					t.Errorf("commands ran %d times, want 2: count before, after now", n)
				}
				return
			}
			in := wantStatus(t, second, workflow.StatusFailed)
			want := "the steps of workflow demo changed since this run started " +
				"(was run:count,wait:ack,run:after; " + tc.fails + "); start it again"
			if !strings.Contains(in.Error, want) {
				t.Errorf("error %q\ndoes not hold %q", in.Error, want)
			}
			if n := lines(t, count); n != 1 {
				t.Errorf("commands ran %d times, want 1: count before, nothing now", n)
			}
			if len(rec.tries) != 0 {
				t.Errorf("Failed ran %d times on a steps change, want 0", len(rec.tries))
			}
		})
	}
}

// TestSandboxedSteps: a sandboxed workflow given no Launch fails its run
// step for good on the first try, with tries left, and its command never
// runs: no step starts outside its sandbox. (command_test.go starts steps
// through a stand-in launcher.)
func TestSandboxedSteps(t *testing.T) {
	count := filepath.Join(t.TempDir(), "count")
	s := sh("s", countScript("true"), count)
	s.Tries, s.Backoff = 3, []time.Duration{time.Minute}
	def := demo(s)
	def.SandboxOff = false
	e, _ := startRun(t, def, nil)
	tick(t, e)
	in := wantStatus(t, e, workflow.StatusFailed)
	if !strings.Contains(in.Error, "workflow demo is sandboxed, but flows has no launcher") {
		t.Errorf("error %q does not say why", in.Error)
	}
	if n := lines(t, count); n != 0 {
		t.Errorf("the command ran %d times, want 0", n)
	}
}

// TestRunWithNoShapeGoesOn: a run whose record holds no shape, as one
// started before runs recorded it, takes the declaration it advances under
// as its own and goes on, running no finished step again.
func TestRunWithNoShapeGoesOn(t *testing.T) {
	dir, count := t.TempDir(), filepath.Join(t.TempDir(), "count")
	c := &clock{now: t0}
	store, err := workflow.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	old := workflow.New(store, workflow.Config{Now: c.Now})
	// What flow.New ran before it recorded a shape: the declared steps,
	// by name, with no _shape step.
	if err := old.Register("demo", func(r *workflow.Run) error {
		if err := r.Do("count", func(context.Context) error {
			return os.WriteFile(count, []byte("x\n"), 0o600)
		}); err != nil {
			return err
		}
		_, _, err := workflow.WaitFor[json.RawMessage](r, "ack", 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Start("demo", runID, nil); err != nil {
		t.Fatal(err)
	}
	tick(t, old)
	wantStatus(t, old, workflow.StatusWaiting)

	def := demo(sh("count", countScript(`echo '"again"'`), count), wait("ack", 0),
		sh("after", `cat >/dev/null; echo '"after"'`))
	next := newEngine(t, dir, c, def, flow.Finish{})
	if err := next.Resume(runID, "ack", true); err != nil {
		t.Fatal(err)
	}
	tick(t, next)
	wantStatus(t, next, workflow.StatusCompleted)
	if n := lines(t, count); n != 1 {
		t.Errorf("count ran %d times, want 1", n)
	}
	if got, want := output(t, next).Shape, flow.ShapeOf(def).Hash; got != want {
		t.Errorf("output shape = %q, want the declaration's %q", got, want)
	}
}
