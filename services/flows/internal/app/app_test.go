package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/services/flows/internal/app/apptest"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// TestMain drops the service log, which would bury a failure in the test
// output.
func TestMain(m *testing.M) {
	log.SetOutput(io.Discard)
	os.Exit(m.Run())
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
// settings, and New refuses a sandboxed workflow without them
// (sandbox_test.go builds sandboxed ones).
func flowDef(name string, workers int, steps ...config.Step) config.Workflow {
	return config.Workflow{Name: name, Workers: workers, SandboxOff: true, Steps: steps}
}

func newApp(t *testing.T, cfg config.Config, stateDir string, clock app.Clock) *app.App {
	t.Helper()
	a, err := app.New(cfg, stateDir, clock)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// run runs a until the returned func is called or the test ends.
func run(t *testing.T, a *app.App) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.Run(ctx)
	}()
	stop = func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return stop
}

func start(t *testing.T, a *app.App, name, key string) string {
	t.Helper()
	id, created, err := a.Start(name, key, json.RawMessage(`{"key":"`+key+`"}`))
	if err != nil || !created {
		t.Fatalf("Start(%s, %s) = %v, %v, want created", name, key, created, err)
	}
	return id
}

// runWhen polls the run id until ok holds for it, and returns it.
func runWhen(t *testing.T, a *app.App, id string, ok func(workflow.Info) bool) workflow.Info {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		in, err := a.Get(id)
		if err == nil && ok(in) {
			return in
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s never got there; last %+v, %v", id, in, err)
		}
		time.Sleep(time.Millisecond)
	}
}

func hasStatus(s workflow.Status) func(workflow.Info) bool {
	return func(in workflow.Info) bool { return in.Status == s }
}

// waitFor returns what Wait returns for sel, failing the test on an error.
func waitFor(t *testing.T, a *app.App, sel app.Selection) app.WaitResult {
	t.Helper()
	res, err := a.Wait(context.Background(), sel)
	if err != nil {
		t.Fatalf("Wait(%+v): %v", sel, err)
	}
	return res
}

// TestRetryWakesAtItsTime: a failed try waits for its backoff on the
// clock, and the tick loop's alarm runs the next try when the clock gets
// there, with no poke.
func TestRetryWakesAtItsTime(t *testing.T) {
	step := sh("s", `if [ "$FLOWS_TRY" = 1 ]; then exit 1; fi; echo done`)
	step.Tries, step.Backoff = 2, []time.Duration{time.Minute}
	clock := apptest.NewClock(t0)
	a := newApp(
		t,
		config.Config{Workflows: []config.Workflow{flowDef("demo", 1, step)}},
		t.TempDir(),
		clock,
	)
	run(t, a)
	id := start(t, a, "demo", "k1")
	in := runWhen(t, a, id, hasStatus(workflow.StatusWaiting))
	if !in.WakeAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("wake at %v after the failed try, want %v", in.WakeAt, t0.Add(time.Minute))
	}
	clock.Add(time.Minute)
	runWhen(t, a, id, hasStatus(workflow.StatusCompleted))
}

// TestWorkersBoundTheRunsUnderWay: with workers = 1, the second of two
// pending runs stays pending while the first runs.
func TestWorkersBoundTheRunsUnderWay(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	gate := sh("gate", `while [ ! -e "$1" ]; do sleep 0.002; done`, release)
	a := newApp(t, config.Config{Workflows: []config.Workflow{flowDef("demo", 1, gate)}},
		t.TempDir(), apptest.NewClock(t0))
	first, second := start(t, a, "demo", "a"), start(t, a, "demo", "b")
	run(t, a)

	runWhen(t, a, first, hasStatus(workflow.StatusRunning))
	if in, err := a.Get(second); err != nil || in.Status != workflow.StatusPending {
		t.Fatalf("second run = %+v, %v while the first runs, want pending", in, err)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	runWhen(t, a, first, hasStatus(workflow.StatusCompleted))
	runWhen(t, a, second, hasStatus(workflow.StatusCompleted))
}

// TestRestartKeepsRuns: a new app on the same state directory finds the
// finished runs, a waiting run that still waits and can be finished, and
// the limit's count.
func TestRestartKeepsRuns(t *testing.T) {
	stateDir := t.TempDir()
	demo := flowDef("demo", 1, sh("work", "echo 1"), waitStep("ack"))
	demo.Limit = config.Limit{Tries: 10, Per: time.Hour}
	cfg := config.Config{
		Workflows: []config.Workflow{demo, flowDef("done", 1, sh("work", "echo 2"))},
	}
	clock := apptest.NewClock(t0)

	first := newApp(t, cfg, stateDir, clock)
	stop := run(t, first)
	waiting, finished := start(t, first, "demo", "k1"), start(t, first, "done", "k1")
	runWhen(t, first, finished, hasStatus(workflow.StatusCompleted))
	if res := waitFor(t, first, app.Selection{IDs: []string{waiting}, For: "ack", Timeout: 10 * time.Second}); res.Reason != app.ReasonWaiting {
		t.Fatalf("before the restart: wait = %+v, want waiting", res)
	}
	stop()

	second := newApp(t, cfg, stateDir, clock)
	if in, err := second.Get(finished); err != nil || in.Status != workflow.StatusCompleted {
		t.Fatalf("after the restart: %s = %+v, %v, want completed", finished, in, err)
	}
	if res := waitFor(t, second, app.Selection{IDs: []string{waiting}, For: "ack"}); res.Reason != app.ReasonWaiting {
		t.Fatalf("after the restart: wait = %+v, want %s still waiting", res, waiting)
	}
	if row := second.State().Workflows[0]; row.Name != "demo" || row.Waiting != 1 ||
		row.Limit == nil ||
		row.Limit.Used != 1 {
		t.Fatalf(
			"after the restart: state %+v (limit %+v), want demo with 1 waiting and 1 try used",
			row,
			row.Limit,
		)
	}
	run(t, second)
	if err := second.Send(waiting, "ack", json.RawMessage(`true`)); err != nil {
		t.Fatal(err)
	}
	runWhen(t, second, waiting, hasStatus(workflow.StatusCompleted))
}

// TestUndeclaredRunDirsAreListedAndLeftAlone: the runs of a workflow the
// config dropped get no engine and stay on disk.
func TestUndeclaredRunDirsAreListedAndLeftAlone(t *testing.T) {
	stateDir := t.TempDir()
	gone := filepath.Join(stateDir, "runs", "gone")
	runFile := filepath.Join(gone, "gone.k1.json")
	if err := os.MkdirAll(gone, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runFile, []byte(`{"id":"gone.k1","status":"pending"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Workflows: []config.Workflow{flowDef("demo", 1, sh("work", "true"))}}
	a := newApp(t, cfg, stateDir, apptest.NewClock(t0))
	stop := run(t, a)
	start(t, a, "demo", "k1")
	stop()

	dirs, err := app.UndeclaredRunDirs(stateDir, cfg.Workflows)
	if err != nil || len(dirs) != 1 || dirs[0] != gone {
		t.Fatalf("UndeclaredRunDirs = %v, %v, want [%s]", dirs, err, gone)
	}
	if data, err := os.ReadFile(runFile); err != nil ||
		string(data) != `{"id":"gone.k1","status":"pending"}` {
		t.Errorf("the undeclared run file is %q, %v, want it as it was", data, err)
	}
	if _, err := a.Get("gone.k1"); !errors.Is(err, app.ErrUnknownWorkflow) {
		t.Errorf("Get(gone.k1) = %v, want ErrUnknownWorkflow", err)
	}
	if rows := a.State().Workflows; len(rows) != 1 || rows[0].Name != "demo" {
		t.Errorf("state rows = %+v, want demo alone", rows)
	}
	if dirs, err := app.UndeclaredRunDirs(t.TempDir(), nil); err != nil || dirs != nil {
		t.Errorf("UndeclaredRunDirs of a new state dir = %v, %v, want none", dirs, err)
	}
}

// TestWaitSeesASaveBetweenItsLookAndItsHold: a waiter that looks before a
// run exists returns once the run reaches its wait, with no poll.
func TestWaitSeesASaveBetweenItsLookAndItsHold(t *testing.T) {
	a := newApp(t, config.Config{Workflows: []config.Workflow{flowDef("demo", 1, waitStep("ack"))}},
		t.TempDir(), apptest.NewClock(t0))
	run(t, a)
	got := make(chan app.WaitResult, 1)
	go func() {
		res, _ := a.Wait(
			context.Background(),
			app.Selection{Prefixes: []string{"demo."}, For: "ack", Timeout: 10 * time.Second},
		)
		got <- res
	}()
	start(t, a, "demo", "k1")
	if res := <-got; res.Reason != app.ReasonWaiting || res.Run.ID != "demo.k1" {
		t.Fatalf("wait = %+v, want demo.k1 waiting", res)
	}
}

// TestWaitEndsWithItsContext: a held wait returns the context's error.
func TestWaitEndsWithItsContext(t *testing.T) {
	a := newApp(t, config.Config{Workflows: []config.Workflow{flowDef("demo", 1, waitStep("ack"))}},
		t.TempDir(), apptest.NewClock(t0))
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan error, 1)
	go func() {
		_, err := a.Wait(ctx, app.Selection{Prefixes: []string{"demo."}, Timeout: time.Hour})
		got <- err
	}()
	cancel()
	if err := <-got; !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait after cancel = %v, want context.Canceled", err)
	}
}
