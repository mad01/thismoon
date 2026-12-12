package app_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // Europe/Stockholm on any machine

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/events/eventstest"
	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/services/flows/internal/app/apptest"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

// The run ids of the firings these tests use; t0 is 09:00 UTC on
// 2026-12-01.
const (
	at0900 = "demo.at-2026-12-01-0900z"
	at0915 = "demo.at-2026-12-01-0915z"
	at0930 = "demo.at-2026-12-01-0930z"
	at0945 = "demo.at-2026-12-01-0945z"
	at1000 = "demo.at-2026-12-01-1000z"
	at1100 = "demo.at-2026-12-01-1100z"
	at1400 = "demo.at-2026-12-01-1400z"
)

// TestScheduleStartsEachFiringOnce: the first look starts the newest
// firing with the firing as its input, the looks until the next firing
// start nothing, and the next firing starts its own run.
func TestScheduleStartsEachFiringOnce(t *testing.T) {
	clock := apptest.NewClock(t0.Add(5 * time.Minute))
	stateDir := t.TempDir()
	cfg := scheduleConfig(scheduledDef(every(15*time.Minute, ""), okStep))
	a := newApp(t, cfg, stateDir, clock)
	run(t, a)

	nextLookAt(t, clock, t0.Add(6*time.Minute))
	runWhen(t, a, at0900, hasStatus(workflow.StatusCompleted))
	unfinishedAre(t, a, 0)
	want := json.RawMessage(`{"schedule":{"at":"2026-12-01T09:00:00Z","spec":"every 15m"}}`)
	if got := runInput(t, stateDir, at0900); !sameJSON(t, got, want) {
		t.Errorf("input %s, want %s", got, want)
	}
	scheduleIs(t, a, app.ScheduleState{
		Spec: "every 15m", Overlap: "wait", Next: t0.Add(15 * time.Minute), Last: t0, Run: at0900,
	})

	for minute := 6; minute <= 15; minute++ { // a look at 09:06, 09:07, ... 09:15
		clock.Add(time.Minute)
		nextLookAt(t, clock, t0.Add(time.Duration(minute+1)*time.Minute))
	}
	runWhen(t, a, at0915, hasStatus(workflow.StatusCompleted))
	if got := ids(runsOf(t, a, "demo")); !slices.Equal(got, []string{at0900, at0915}) {
		t.Errorf("runs = %v, want one per firing", got)
	}
}

// TestScheduleRestartStartsNothingTwice: a new app on the same state
// directory, within the same firing, finds the firing's run, unfinished,
// and starts nothing; the run does not wait behind itself.
func TestScheduleRestartStartsNothingTwice(t *testing.T) {
	clock := apptest.NewClock(t0)
	stateDir := t.TempDir()
	cfg := scheduleConfig(scheduledDef(every(time.Hour, config.OverlapWait), waitStep("ack")))
	a := newApp(t, cfg, stateDir, clock)
	stop := run(t, a)
	nextLookAt(t, clock, t0.Add(time.Minute))
	runWhen(t, a, at0900, waitingAt("ack"))
	stop()

	clock.Add(30 * time.Minute)
	a = newApp(t, cfg, stateDir, clock)
	run(t, a)
	nextLookAt(t, clock, t0.Add(31*time.Minute))
	if got := ids(runsOf(t, a, "demo")); !slices.Equal(got, []string{at0900}) {
		t.Errorf("runs after the restart = %v, want %s only", got, at0900)
	}
	scheduleIs(t, a, app.ScheduleState{
		Spec: "every 1h", Overlap: "wait", Next: t0.Add(time.Hour), Last: t0, Run: at0900,
	})
	send(t, a, at0900)
	runWhen(t, a, at0900, hasStatus(workflow.StatusCompleted))
}

// TestScheduleCatchesUpOnceAfterAJump: the clock jumps five hours between
// two looks, as when the Mac sleeps; the next look starts the newest
// firing only, and drops none, since none waited.
func TestScheduleCatchesUpOnceAfterAJump(t *testing.T) {
	clock := apptest.NewClock(t0)
	cfg := scheduleConfig(scheduledDef(every(15*time.Minute, config.OverlapStart), waitStep("ack")))
	a := newApp(t, cfg, t.TempDir(), clock)
	run(t, a)
	nextLookAt(t, clock, t0.Add(time.Minute))

	clock.Add(5*time.Hour + 7*time.Minute)
	nextLookAt(t, clock, t0.Add(5*time.Hour+8*time.Minute))
	runWhen(t, a, at1400, waitingAt("ack"))
	if got := ids(runsOf(t, a, "demo")); !slices.Equal(got, []string{at0900, at1400}) {
		t.Errorf("runs after the jump = %v, want %s and %s", got, at0900, at1400)
	}
	scheduleIs(t, a, app.ScheduleState{
		Spec: "every 15m", Overlap: "start",
		Next: t0.Add(5*time.Hour + 15*time.Minute), Last: t0.Add(5 * time.Hour), Run: at1400,
	})
}

// TestScheduleWaitHoldsTheNextFiring: with overlap "wait", a firing waits
// while the scheduled run before it is unfinished and starts at the first
// look after that run ends; a firing that still waits when a newer one
// comes is dropped.
func TestScheduleWaitHoldsTheNextFiring(t *testing.T) {
	clock := apptest.NewClock(t0)
	cfg := scheduleConfig(scheduledDef(every(15*time.Minute, config.OverlapWait), waitStep("ack")))
	a := newApp(t, cfg, t.TempDir(), clock)
	run(t, a)
	nextLookAt(t, clock, t0.Add(time.Minute))
	runWhen(t, a, at0900, waitingAt("ack"))

	clock.Add(15 * time.Minute)
	nextLookAt(t, clock, t0.Add(16*time.Minute))
	waiting := app.ScheduleState{
		Spec: "every 15m", Overlap: "wait", Next: t0.Add(30 * time.Minute),
		Last: t0.Add(15 * time.Minute), Run: at0915, Skipped: app.SkipWaiting, BlockedBy: at0900,
	}
	scheduleIs(t, a, waiting)
	if got := ids(runsOf(t, a, "demo")); !slices.Equal(got, []string{at0900}) {
		t.Fatalf("runs while %s is unfinished = %v, want it alone", at0900, got)
	}

	send(t, a, at0900)
	unfinishedAre(t, a, 0)
	clock.Add(time.Minute)
	nextLookAt(t, clock, t0.Add(17*time.Minute))
	runWhen(t, a, at0915, waitingAt("ack"))
	started := waiting
	started.Skipped, started.BlockedBy = "", ""
	scheduleIs(t, a, started)

	// 09:30 waits behind 09:15, and 09:45 comes before 09:15 ends.
	clock.Add(14 * time.Minute)
	nextLookAt(t, clock, t0.Add(31*time.Minute))
	clock.Add(15 * time.Minute)
	nextLookAt(t, clock, t0.Add(46*time.Minute))
	scheduleIs(t, a, app.ScheduleState{
		Spec: "every 15m", Overlap: "wait", Next: t0.Add(time.Hour), Last: t0.Add(45 * time.Minute),
		Run: at0945, Skipped: app.SkipWaiting, BlockedBy: at0915, Dropped: 1, DroppedSinceStart: 1,
	})
	if got := ids(runsOf(t, a, "demo")); !slices.Equal(got, []string{at0900, at0915}) {
		t.Errorf("runs = %v, want no run of %s or %s", got, at0930, at0945)
	}
}

// TestScheduleDropsSinceTheLastStart: DroppedSinceStart counts the
// firings dropped since a firing last started, and Dropped every one since
// serve started. A firing that waits behind a run that has dropped none
// has none since the start, however many dropped before it.
func TestScheduleDropsSinceTheLastStart(t *testing.T) {
	clock := apptest.NewClock(t0)
	cfg := scheduleConfig(scheduledDef(every(15*time.Minute, config.OverlapWait), waitStep("ack")))
	a := newApp(t, cfg, t.TempDir(), clock)
	run(t, a)
	nextLookAt(t, clock, t0.Add(time.Minute))
	runWhen(t, a, at0900, waitingAt("ack"))
	for _, minute := range []int{15, 30} { // 09:15 waits behind 09:00, and drops at 09:30
		clock.Add(15 * time.Minute)
		nextLookAt(t, clock, t0.Add(time.Duration(minute+1)*time.Minute))
	}
	dropped := app.ScheduleState{
		Spec: "every 15m", Overlap: "wait", Next: t0.Add(45 * time.Minute),
		Last: t0.Add(30 * time.Minute), Run: at0930, Skipped: app.SkipWaiting, BlockedBy: at0900,
		Dropped: 1, DroppedSinceStart: 1,
	}
	scheduleIs(t, a, dropped)

	send(t, a, at0900)
	unfinishedAre(t, a, 0)
	clock.Add(time.Minute)
	nextLookAt(t, clock, t0.Add(32*time.Minute))
	runWhen(t, a, at0930, waitingAt("ack"))
	started := dropped
	started.Skipped, started.BlockedBy, started.DroppedSinceStart = "", "", 0
	scheduleIs(t, a, started)

	clock.Add(14 * time.Minute) // 09:45 waits behind 09:30, which has dropped none
	nextLookAt(t, clock, t0.Add(46*time.Minute))
	scheduleIs(t, a, app.ScheduleState{
		Spec: "every 15m", Overlap: "wait", Next: t0.Add(time.Hour),
		Last: t0.Add(45 * time.Minute), Run: at0945, Skipped: app.SkipWaiting, BlockedBy: at0930,
		Dropped: 1,
	})

	clock.Add(15 * time.Minute) // 09:45 drops behind 09:30
	nextLookAt(t, clock, t0.Add(time.Hour+time.Minute))
	scheduleIs(t, a, app.ScheduleState{
		Spec: "every 15m", Overlap: "wait", Next: t0.Add(75 * time.Minute),
		Last: t0.Add(time.Hour), Run: at1000, Skipped: app.SkipWaiting, BlockedBy: at0930,
		Dropped: 2, DroppedSinceStart: 1,
	})
}

// TestScheduleStartRunsBeside: with overlap "start", a firing starts its
// run while the scheduled run before it is unfinished.
func TestScheduleStartRunsBeside(t *testing.T) {
	clock := apptest.NewClock(t0)
	cfg := scheduleConfig(scheduledDef(every(15*time.Minute, config.OverlapStart), waitStep("ack")))
	a := newApp(t, cfg, t.TempDir(), clock)
	run(t, a)
	nextLookAt(t, clock, t0.Add(time.Minute))
	runWhen(t, a, at0900, waitingAt("ack"))

	clock.Add(15 * time.Minute)
	nextLookAt(t, clock, t0.Add(16*time.Minute))
	runWhen(t, a, at0915, waitingAt("ack"))
	runWhen(t, a, at0900, waitingAt("ack"))
}

// TestScheduleSkipsAFiringOlderThanPruneAfter: a daily firing an hour and
// a half old, with prune_after one hour, starts nothing.
func TestScheduleSkipsAFiringOlderThanPruneAfter(t *testing.T) {
	clock := apptest.NewClock(t0)
	cfg := scheduleConfig(scheduledDef(daily(7, 30), okStep))
	cfg.PruneAfter = time.Hour
	a := newApp(t, cfg, t.TempDir(), clock)
	run(t, a)
	nextLookAt(t, clock, t0.Add(time.Minute))
	scheduleIs(t, a, app.ScheduleState{
		Spec: "daily 07:30", Overlap: "wait", Next: t0.Add(22*time.Hour + 30*time.Minute),
		Last: t0.Add(-90 * time.Minute), Run: "demo.at-2026-12-01-0730z", Skipped: app.SkipTooOld,
	})
	if runs := runsOf(t, a, "demo"); len(runs) != 0 {
		t.Errorf("runs = %v, want none", ids(runs))
	}
}

// TestSchedulePrunedFiringDoesNotStartAgain: the prune boundary and the
// scheduler's together. Once prune removes a firing's run, the firing is
// older than prune_after, so no look starts it again.
func TestSchedulePrunedFiringDoesNotStartAgain(t *testing.T) {
	clock := apptest.NewClock(t0)
	cfg := scheduleConfig(scheduledDef(daily(9, 0), okStep))
	cfg.PruneAfter = time.Hour
	a := newApp(t, cfg, t.TempDir(), clock)
	run(t, a)
	runWhen(t, a, at0900, hasStatus(workflow.StatusCompleted))
	nextLookAt(t, clock, t0.Add(time.Minute))
	passAt(t, a, clock, t0)

	for hour := 1; hour <= 2; hour++ {
		clock.Add(time.Hour)
		at := t0.Add(time.Duration(hour) * time.Hour)
		nextLookAt(t, clock, at.Add(time.Minute))
		passAt(t, a, clock, at)
	}
	if got := a.State().Prune.Removed; got != 1 {
		t.Fatalf("runs removed by the pass at 11:00 = %d, want 1 (%s)", got, at0900)
	}
	clock.Add(time.Minute)
	nextLookAt(t, clock, t0.Add(2*time.Hour+2*time.Minute))
	if runs := runsOf(t, a, "demo"); len(runs) != 0 {
		t.Errorf("runs after the prune = %v, want none", ids(runs))
	}
	if got := scheduleOf(t, a); got.Run != at0900 || got.Skipped != app.SkipTooOld {
		t.Errorf("schedule = %+v, want %s skipped as %s", got, at0900, app.SkipTooOld)
	}
}

// TestScheduleBesideOn: a workflow with both `on` and `schedule` starts a
// run for each. A run an event started does not hold a firing back: only
// a run of a firing does.
func TestScheduleBesideOn(t *testing.T) {
	events := eventstest.Start(t)
	def := scheduledDef(every(time.Hour, config.OverlapWait), waitStep("ack"))
	def.On = []string{"demo.hello"}
	cfg := eventsConfig(events, def)
	cfg.PruneAfter = 0
	clock := apptest.NewClock(t0)
	a := newApp(t, cfg, t.TempDir(), clock)
	run(t, a)
	following(t, a)
	nextLookAt(t, clock, t0.Add(time.Minute))
	runWhen(t, a, at0900, waitingAt("ack"))
	handled(t, a, post(t, events, demoEvent("demo.hello", "k1")))
	runWhen(t, a, "demo.k1", waitingAt("ack"))

	clock.Add(time.Hour)
	nextLookAt(t, clock, t0.Add(time.Hour+time.Minute))
	if got := scheduleOf(t, a); got.BlockedBy != at0900 {
		t.Fatalf("schedule = %+v, want %s waiting for %s", got, at1000, at0900)
	}
	send(t, a, at0900)
	unfinishedAre(t, a, 1) // demo.k1
	clock.Add(time.Minute)
	nextLookAt(t, clock, t0.Add(time.Hour+2*time.Minute))
	runWhen(t, a, at1000, waitingAt("ack"))
	runWhen(t, a, "demo.k1", waitingAt("ack"))
}

// TestScheduleWaitsForFiringsOnly: with overlap "wait", an unfinished run
// whose key only starts like a firing's, such as one started by hand as
// demo.at-test, does not hold a firing back.
func TestScheduleWaitsForFiringsOnly(t *testing.T) {
	clock := apptest.NewClock(t0)
	cfg := scheduleConfig(scheduledDef(every(time.Hour, config.OverlapWait), waitStep("ack")))
	a := newApp(t, cfg, t.TempDir(), clock)
	if _, _, err := a.Start("demo", "at-test", nil); err != nil {
		t.Fatal(err)
	}
	run(t, a)
	nextLookAt(t, clock, t0.Add(time.Minute))
	if got := scheduleOf(t, a); got.Skipped != "" || got.BlockedBy != "" {
		t.Errorf("schedule = %+v, want %s started, not waiting for demo.at-test", got, at0900)
	}
	runWhen(t, a, at0900, waitingAt("ack"))
}

// TestScheduleStartTakesNoTry: a start is no try, so a firing starts its
// run while the workflow's limit is used up; the limit holds the run's
// step, and a held run is unfinished, so the next firing waits behind it.
func TestScheduleStartTakesNoTry(t *testing.T) {
	clock := apptest.NewClock(t0)
	def := scheduledDef(every(time.Hour, config.OverlapWait), okStep)
	def.Limit = config.Limit{Tries: 1, Per: 24 * time.Hour}
	a := newApp(t, scheduleConfig(def), t.TempDir(), clock)
	run(t, a)
	runWhen(t, a, at0900, hasStatus(workflow.StatusCompleted))
	unfinishedAre(t, a, 0)
	nextLookAt(t, clock, t0.Add(time.Minute))

	clock.Add(time.Hour)
	nextLookAt(t, clock, t0.Add(time.Hour+time.Minute))
	runWhen(t, a, at1000, func(in workflow.Info) bool { return in.Held != "" })

	clock.Add(time.Hour)
	nextLookAt(t, clock, t0.Add(2*time.Hour+time.Minute))
	if got := scheduleOf(t, a); got.Run != at1100 || got.BlockedBy != at1000 {
		t.Errorf("schedule = %+v, want %s waiting for the held %s", got, at1100, at1000)
	}
}

// TestScheduleDailyReadsTheClockZone: a daily time is local to the zone
// of the clock New reads, and the run key is the firing's UTC instant.
func TestScheduleDailyReadsTheClockZone(t *testing.T) {
	stockholm, err := time.LoadLocation("Europe/Stockholm")
	if err != nil {
		t.Fatal(err)
	}
	clock := apptest.NewClock(time.Date(2026, 12, 12, 7, 30, 0, 0, stockholm))
	stateDir := t.TempDir()
	a := newApp(t, scheduleConfig(scheduledDef(daily(7, 30), okStep)), stateDir, clock)
	run(t, a)
	id := "demo.at-2026-12-12-0630z"
	runWhen(t, a, id, hasStatus(workflow.StatusCompleted))
	want := json.RawMessage(`{"schedule":{"at":"2026-12-12T06:30:00Z","spec":"daily 07:30"}}`)
	if got := runInput(t, stateDir, id); !sameJSON(t, got, want) {
		t.Errorf("input %s, want %s", got, want)
	}
}

// TestScheduleBadSpecIsAnError: New refuses a schedule config.Load would
// refuse, such as a config built by hand with an every below a minute.
func TestScheduleBadSpecIsAnError(t *testing.T) {
	cfg := scheduleConfig(scheduledDef(every(30*time.Second, ""), okStep))
	_, err := app.New(cfg, t.TempDir(), apptest.NewClock(t0))
	if err == nil || !strings.Contains(err.Error(), "workflow demo") {
		t.Errorf("New = %v, want an error that names workflow demo", err)
	}
}

// TestScheduleLoopEndsWithRun: once Run returns, the scheduler has ended:
// no goroutine is left and no alarm is set.
func TestScheduleLoopEndsWithRun(t *testing.T) {
	before := runtime.NumGoroutine()
	t.Run("run", func(t *testing.T) {
		clock := apptest.NewClock(t0)
		cfg := scheduleConfig(scheduledDef(every(15*time.Minute, ""), waitStep("ack")))
		a := newApp(t, cfg, t.TempDir(), clock)
		stop := run(t, a)
		nextLookAt(t, clock, t0.Add(time.Minute))
		runWhen(t, a, at0900, waitingAt("ack"))
		stop()
		if got := clock.Alarms(); len(got) != 0 {
			t.Errorf("alarms after Run returned = %v, want none", got)
		}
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

// scheduledDef is the workflow demo, with one worker, started by s.
func scheduledDef(s config.Schedule, steps ...config.Step) config.Workflow {
	def := flowDef("demo", 1, steps...)
	def.Schedule = s
	return def
}

// scheduleConfig declares defs with no events and no prune, so the only
// alarms the clock holds are the scheduler's and the tick loops'.
func scheduleConfig(defs ...config.Workflow) config.Config {
	return config.Config{Workflows: defs}
}

func every(d time.Duration, o config.Overlap) config.Schedule {
	return config.Schedule{Kind: config.ScheduleEvery, Every: d, Overlap: o}
}

func daily(hour, minute int) config.Schedule {
	return config.Schedule{Kind: config.ScheduleDaily, Hour: hour, Minute: minute}
}

// nextLookAt waits until the scheduler has looked and waits for its next
// look at at. Each look sets a new alarm, so a test moves the clock on
// only once it is set.
func nextLookAt(t *testing.T, clock *apptest.Clock, at time.Time) {
	t.Helper()
	eventually(t, "the scheduler waits until "+at.Format(time.RFC3339), func() bool {
		return slices.ContainsFunc(clock.Alarms(), at.Equal)
	})
}

// unfinishedAre waits until the hub, which the scheduler reads, holds n
// unfinished runs of demo. A run file shows a run finished a moment
// before the hub does, so a test that moves the clock once runWhen sees a
// run finish could have the next look find it unfinished.
func unfinishedAre(t *testing.T, a *app.App, n int) {
	t.Helper()
	eventually(t, fmt.Sprintf("%d unfinished runs of demo", n), func() bool {
		for _, w := range a.State().Workflows {
			if w.Name == "demo" {
				return w.Pending+w.Running+w.Waiting+w.Held == n
			}
		}
		return false
	})
}

// scheduleOf returns how the schedule of the workflow demo stands.
func scheduleOf(t *testing.T, a *app.App) app.ScheduleState {
	t.Helper()
	for _, w := range a.State().Workflows {
		if w.Name == "demo" && w.Schedule != nil {
			return *w.Schedule
		}
	}
	t.Fatal("the state shows no schedule for demo")
	return app.ScheduleState{}
}

// scheduleIs fails the test unless the schedule of the workflow demo
// stands as want. Times compare as instants.
func scheduleIs(t *testing.T, a *app.App, want app.ScheduleState) {
	t.Helper()
	got := scheduleOf(t, a)
	got.Next, got.Last = got.Next.UTC(), got.Last.UTC()
	want.Next, want.Last = want.Next.UTC(), want.Last.UTC()
	if got != want {
		t.Errorf("schedule = %+v,\nwant %+v", got, want)
	}
}

// runInput returns the input saved in the run file of id.
func runInput(t *testing.T, stateDir, id string) json.RawMessage {
	t.Helper()
	name, _, _ := strings.Cut(id, ".")
	data, err := os.ReadFile(filepath.Join(stateDir, "runs", name, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		Input json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	return rec.Input
}
