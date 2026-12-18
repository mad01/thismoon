package app_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/services/flows/internal/app/apptest"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

// TestDueRunStartsWhileAnotherRunBlocks: with two workers, a run whose
// retry or limit hold ends on the clock starts then, while another run of
// the same workflow still blocks in its step.
func TestDueRunStartsWhileAnotherRunBlocks(t *testing.T) {
	cases := []struct {
		name  string
		late  string       // what the step does in the run that is not slow
		limit config.Limit // the workflow's limit
		wait  time.Duration
	}{
		{"a retry", `if [ "$FLOWS_TRY" = 1 ]; then exit 1; fi`, config.Limit{}, time.Minute},
		{"a limit hold", `true`, config.Limit{Tries: 1, Per: time.Hour}, time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			release := filepath.Join(t.TempDir(), "release")
			started := filepath.Join(t.TempDir(), "started")
			step := sh("s", `case "$FLOWS_RUN" in
*.slow) : > "$2"; while [ ! -e "$1" ]; do sleep 0.002; done ;;
*) `+tc.late+` ;;
esac`, release, started)
			step.Tries, step.Backoff = 2, []time.Duration{time.Minute}
			step.Timeout = time.Hour // slow ends when the test says, not on a timeout
			demo := flowDef("demo", 2, step)
			demo.Limit = tc.limit
			clock := apptest.NewClock(t0)
			a := newApp(t, config.Config{Workflows: []config.Workflow{demo}}, t.TempDir(), clock)
			run(t, a)

			slow := start(t, a, "demo", "slow")
			stepStarted(t, started)
			late := start(t, a, "demo", "late")
			in := runWhen(t, a, late, hasStatus(workflow.StatusWaiting))
			if !in.WakeAt.Equal(t0.Add(tc.wait)) {
				t.Fatalf("late wakes at %v, want %v", in.WakeAt, t0.Add(tc.wait))
			}
			// The tick loop is inside Tick while slow blocks, so an alarm at
			// late's wake time is the engine's own.
			alarmAt(t, clock, in.WakeAt)
			wantRunning(t, a, slow)
			clock.Add(tc.wait)
			runWhen(t, a, late, hasStatus(workflow.StatusCompleted))
			wantRunning(t, a, slow)

			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			runWhen(t, a, slow, hasStatus(workflow.StatusCompleted))
		})
	}
}

// TestLimitWindowFullAgainHoldsTheRunLeftOutWhileAnotherBlocks: slow fills
// the first window of a one-try limit and one late run the next, so the
// late run left out is held twice in one Tick call, each time until a
// later window; it starts when its window opens, while slow still blocks.
func TestLimitWindowFullAgainHoldsTheRunLeftOutWhileAnotherBlocks(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	started := filepath.Join(t.TempDir(), "started")
	step := sh("s", `case "$FLOWS_RUN" in
*.slow) : > "$2"; while [ ! -e "$1" ]; do sleep 0.002; done ;;
esac`, release, started)
	step.Timeout = time.Hour // slow ends when the test says, not on a timeout
	demo := flowDef("demo", 2, step)
	demo.Limit = config.Limit{Tries: 1, Per: time.Hour}
	clock := apptest.NewClock(t0)
	a := newApp(t, config.Config{Workflows: []config.Workflow{demo}}, t.TempDir(), clock)
	run(t, a)

	slow := start(t, a, "demo", "slow")
	stepStarted(t, started)
	late := []string{start(t, a, "demo", "late-a"), start(t, a, "demo", "late-b")}
	for _, id := range late {
		runWhen(t, a, id, func(in workflow.Info) bool {
			return in.Held != "" && in.WakeAt.Equal(t0.Add(time.Hour))
		})
	}
	for _, at := range []time.Time{t0.Add(time.Hour), t0.Add(2 * time.Hour)} {
		alarmAt(t, clock, at)
		clock.Add(time.Hour)
	}
	for _, id := range late {
		runWhen(t, a, id, hasStatus(workflow.StatusCompleted))
	}
	wantRunning(t, a, slow)

	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	runWhen(t, a, slow, hasStatus(workflow.StatusCompleted))
}

// stepStarted waits until a step has made the file started, its first act.
// A run is running from the start of its advance, before the limit is asked
// about the step's try, so its status does not say the try is taken: a run
// started then can take it first. The step's own file does.
func stepStarted(t *testing.T, started string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the step never made %s", started)
		}
		time.Sleep(time.Millisecond)
	}
}

// wantRunning fails the test unless the run id is running.
func wantRunning(t *testing.T, a *app.App, id string) {
	t.Helper()
	if in, err := a.Get(id); err != nil || in.Status != workflow.StatusRunning {
		t.Fatalf("%s = %+v, %v, want running", id, in, err)
	}
}

// alarmAt waits until the clock has an alarm set at at.
func alarmAt(t *testing.T, clock *apptest.Clock, at time.Time) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !slices.ContainsFunc(clock.Alarms(), at.Equal) {
		if time.Now().After(deadline) {
			t.Fatalf("no alarm at %v; alarms %v", at, clock.Alarms())
		}
		time.Sleep(time.Millisecond)
	}
}
