package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/events/eventstest"
	"github.com/mad01/thismoon/services/flows/internal/app/apptest"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

// TestCatchUpStartsRunsBeforeTheFirstTick: the events that arrived while
// serve was down start their runs in the catch-up Run does before it
// starts the tick loops, so the runs exist, pending, before any tick.
func TestCatchUpStartsRunsBeforeTheFirstTick(t *testing.T) {
	events := eventstest.Start(t)
	stateDir := t.TempDir()
	// The cursor of a serve that read the feed before these events came.
	if err := os.WriteFile(filepath.Join(stateDir, cursorFile), []byte(`{"after":""}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, key := range []string{"k1", "k2"} {
		ev := notify.Event{Source: "demo", Title: "demo event", Kind: "demo.hello", Key: key}
		if err := notify.Send(ctx, events, ev); err != nil {
			t.Fatal(err)
		}
	}
	a, err := New(config.Config{
		EventsURL:  events,
		PruneAfter: config.DefaultPruneAfter,
		Workflows: []config.Workflow{{
			Name: "demo", On: []string{"demo.hello"}, Workers: 1, SandboxOff: true,
			Steps: []config.Step{{Name: "ack", Kind: config.StepWait}},
		}},
	}, stateDir, apptest.NewClock(time.Now()))
	if err != nil {
		t.Fatal(err)
	}

	a.reader.CatchUp(ctx) // what Run does before it starts any tick loop
	for _, id := range []string{"demo.k1", "demo.k2"} {
		in, ok, err := a.engines["demo"].eng.Find(id)
		if err != nil || !ok || in.Status != workflow.StatusPending {
			t.Errorf("run %s after the catch-up = %+v, %v, %v; want it pending", id, in, ok, err)
		}
	}
}
