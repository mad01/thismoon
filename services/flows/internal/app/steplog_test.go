package app_test

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/app/apptest"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

// tryBlocks matches the log of a run of demo whose noisy step fails its
// first try and passes its second, then whose quiet step writes nothing.
var tryBlocks = regexp.MustCompile(`^` +
	`\S+ demo\.k1 noisy 1 start\n\S+ demo\.k1 noisy 1 \| try 1\n` +
	`\S+ demo\.k1 noisy 1 end exit code 1, took \S+\n` +
	`\S+ demo\.k1 noisy 2 start\n\S+ demo\.k1 noisy 2 \| try 2\n` +
	`\S+ demo\.k1 noisy 2 end exit code 0, took \S+\n` +
	`\S+ demo\.k1 quiet 1 start\n\S+ demo\.k1 quiet 1 end exit code 0, took \S+\n$`)

// TestStepLogHoldsEachTry: each try of a run step, a failed one and one
// that writes nothing too, is a block in logs/<workflow>.log, owner only.
func TestStepLogHoldsEachTry(t *testing.T) {
	stateDir := t.TempDir()
	noisy := sh("noisy", `echo "try $FLOWS_TRY" >&2; [ "$FLOWS_TRY" = 2 ]`)
	noisy.Tries, noisy.Backoff = 2, []time.Duration{time.Minute}
	clock := apptest.NewClock(t0)
	def := flowDef("demo", 1, noisy, sh("quiet", "true"))
	a := newApp(t, config.Config{Workflows: []config.Workflow{def}}, stateDir, clock)
	run(t, a)
	id := start(t, a, "demo", "k1")
	runWhen(t, a, id, hasStatus(workflow.StatusWaiting))
	clock.Add(time.Minute)
	runWhen(t, a, id, hasStatus(workflow.StatusCompleted))

	path := filepath.Join(stateDir, "logs", "demo.log")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !tryBlocks.Match(data) {
		t.Errorf("log =\n%s\nwant a block per try", data)
	}
	if info, err := os.Stat(path); err != nil || info.Mode() != 0o600 {
		t.Errorf("Stat(log) = %v, %v; want mode 0600", info, err)
	}
}

// TestStepLogFailureFailsNoStep: with logs/ a file, no log can be written,
// and the run still completes.
func TestStepLogFailureFailsNoStep(t *testing.T) {
	stateDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(stateDir, "logs"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	def := flowDef("demo", 1, sh("s", "echo x >&2"))
	a := newApp(t, config.Config{Workflows: []config.Workflow{def}}, stateDir, apptest.NewClock(t0))
	run(t, a)
	runWhen(t, a, start(t, a, "demo", "k1"), hasStatus(workflow.StatusCompleted))
}
