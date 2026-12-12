package flow_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/cond"
	"github.com/mad01/thismoon/services/flows/internal/config"
	"github.com/mad01/thismoon/services/flows/internal/flow"
)

// untilDone is the until of the repeats here: the field state is "done".
var untilDone = cond.Cond{Field: "state", Equals: "done"}

// poll is a run step called poll that runs script with sh, with args as
// $1 and on, in rounds: until untilDone holds, a minute apart, at most
// rounds times, with atCap at the cap.
func poll(script string, rounds int, atCap config.AtCap, args ...string) config.Step {
	s := sh("poll", script, args...)
	s.Repeat = &config.Repeat{Until: untilDone, Every: time.Minute, Rounds: rounds, AtCap: atCap}
	return s
}

// doneAt is a poll script that counts its tries in the file $1 and prints
// running(n) before round done, and done(n) from round done on.
func doneAt(done int) string {
	return countScript(`if [ "$FLOWS_ROUND" -ge ` + strconv.Itoa(done) + ` ]; then ` +
		`echo '{"state":"done","ok":true,"round":'"$FLOWS_ROUND"'}'; ` +
		`else echo '{"state":"running","round":'"$FLOWS_ROUND"'}'; fi`)
}

// running is what a doneAt script prints in round n before it is done.
func running(n int) string { return fmt.Sprintf(`{"state":"running","round":%d}`, n) }

// done is what a doneAt script prints in round n once it is done.
func done(n int) string { return fmt.Sprintf(`{"state":"done","ok":true,"round":%d}`, n) }

// gated returns s with c as its when, or as its unless.
func gated(s config.Step, unless bool, c cond.Cond) config.Step {
	s.Gate = &cond.Gate{Cond: c, Unless: unless}
	return s
}

// wantRounds fails the test unless the run's state document says want
// rounds of poll ran.
func wantRounds(t *testing.T, e *workflow.Engine, want int) {
	t.Helper()
	if got := output(t, e).Rounds["poll"]; got != want {
		t.Errorf("rounds.poll = %d, want %d", got, want)
	}
}

// wantLines fails the test unless the file at path has want lines: the
// tries a countScript made.
func wantLines(t *testing.T, path string, want int) {
	t.Helper()
	if n := lines(t, path); n != want {
		t.Errorf("tries = %d, want %d", n, want)
	}
}

// startOn starts the run on e, an Engine of the workflow demo.
func startOn(t *testing.T, e *workflow.Engine, input any) {
	t.Helper()
	if ok, err := e.Start("demo", runID, input); err != nil || !ok {
		t.Fatalf("Start = %v, %v, want true, nil", ok, err)
	}
}

func TestRepeatDoneOnRoundOne(t *testing.T) {
	count := filepath.Join(t.TempDir(), "count")
	e, _ := startRun(t, demo(poll(doneAt(1), 30, "", count)), nil)
	tick(t, e)
	wantStatus(t, e, workflow.StatusCompleted)
	sameJSON(t, "steps.poll", output(t, e).Steps["poll"], done(1))
	wantRounds(t, e, 1)
	wantLines(t, count, 1)
}

// TestRepeatDoneOnRoundThree: a round that does not meet until sleeps for
// every, holding the run, and the result is the round that met it; the
// state document shows the rounds so far, and the result once it ends.
func TestRepeatDoneOnRoundThree(t *testing.T) {
	count := filepath.Join(t.TempDir(), "count")
	def := demo(poll(doneAt(3), 30, "", count), sh("after", "cat"))
	e, c := startRun(t, def, nil)
	for round := 1; round <= 2; round++ {
		tick(t, e)
		if in := wantStatus(t, e, workflow.StatusWaiting); !in.WakeAt.Equal(
			c.Now().Add(time.Minute),
		) {
			t.Fatalf("round %d: wake at %v, want a minute on", round, in.WakeAt)
		}
		out := output(t, e)
		if _, ok := out.Steps["poll"]; ok || out.Rounds["poll"] != round {
			t.Fatalf("round %d: steps %v, rounds %v, want no result and %d rounds",
				round, out.Steps, out.Rounds, round)
		}
		c.Add(59 * time.Second)
		tick(t, e)
		wantLines(t, count, round)
		c.Add(time.Second)
	}
	tick(t, e)
	wantStatus(t, e, workflow.StatusCompleted)
	out := output(t, e)
	sameJSON(t, "steps.poll", out.Steps["poll"], done(3))
	wantRounds(t, e, 3)
	wantLines(t, count, 3)
	sameJSON(t, "steps.after (its stdin)", out.Steps["after"],
		`{"run":"demo.k1","workflow":"demo","input":null,"steps":{"poll":`+done(3)+`},`+
			`"rounds":{"poll":3},"shape":"`+flow.ShapeOf(def).Hash+`"}`)
}

// TestRepeatRestartBetweenRounds: an Engine started again between rounds
// goes on at the next round and runs no round again.
func TestRepeatRestartBetweenRounds(t *testing.T) {
	dir, count := t.TempDir(), filepath.Join(t.TempDir(), "count")
	def := demo(poll(doneAt(3), 30, "", count))
	c := &clock{now: t0}
	first := newEngine(t, dir, c, def, flow.Finish{})
	startOn(t, first, nil)
	tick(t, first)
	c.Add(time.Minute)
	tick(t, first)
	wantStatus(t, first, workflow.StatusWaiting)

	second := newEngine(t, dir, c, def, flow.Finish{})
	tick(t, second)
	wantLines(t, count, 2) // the pause has not passed
	c.Add(time.Minute)
	tick(t, second)
	wantStatus(t, second, workflow.StatusCompleted)
	wantLines(t, count, 3)
	wantRounds(t, second, 3)
	sameJSON(t, "steps.poll", output(t, second).Steps["poll"], done(3))
}

// TestRepeatAtCap: the last round that does not meet until fails the run
// with at_cap = "fail", after Finish.Failed for the declared step, and goes
// on with at_cap = "continue"; both keep the last result.
func TestRepeatAtCap(t *testing.T) {
	t.Run("fail", func(t *testing.T) {
		dir, count := t.TempDir(), filepath.Join(t.TempDir(), "count")
		after := filepath.Join(dir, "after")
		def := demo(poll(doneAt(99), 3, config.AtCapFail, count),
			sh("after", countScript("true"), after))
		rec := &failRecorder{}
		c := &clock{now: t0}
		e := newEngine(t, t.TempDir(), c, def, flow.Finish{Failed: rec.failed})
		startOn(t, e, nil)
		for range 3 {
			tick(t, e)
			c.Add(time.Minute)
		}
		in := wantStatus(t, e, workflow.StatusFailed)
		want := `step "poll" did not reach until in 3 rounds`
		if in.Error != want {
			t.Errorf("error %q, want %q", in.Error, want)
		}
		if len(rec.tries) != 1 || rec.tries[0] != (flow.Failure{Step: "poll", Error: want}) {
			t.Errorf("Failed got %+v, want one call for poll with the cap's error", rec.tries)
		}
		sameJSON(t, "Failed saw steps.poll", rec.state.Steps["poll"], running(3))
		sameJSON(t, "steps.poll", output(t, e).Steps["poll"], running(3))
		wantRounds(t, e, 3)
		wantLines(t, count, 3)
		wantLines(t, after, 0)
	})
	t.Run("continue", func(t *testing.T) {
		count := filepath.Join(t.TempDir(), "count")
		onDone := cond.Cond{Step: "poll", Field: "state", Equals: "done"}
		def := demo(poll(doneAt(99), 2, config.AtCapContinue, count),
			gated(sh("fetch", `echo '"fetched"'`), false, onDone),
			gated(sh("warn", `echo '"warned"'`), true, onDone))
		e, c := startRun(t, def, nil)
		tick(t, e)
		c.Add(time.Minute)
		tick(t, e)
		wantStatus(t, e, workflow.StatusCompleted)
		out := output(t, e)
		sameJSON(t, "steps.poll", out.Steps["poll"], running(2))
		sameJSON(t, "steps.fetch", out.Steps["fetch"], flow.Skipped)
		sameJSON(t, "steps.warn", out.Steps["warn"], `"warned"`)
		wantRounds(t, e, 2)
	})
}

// TestRepeatOfChangedFile: a change to rounds, every or until between
// rounds reaches the rounds not yet run, and fails no run.
func TestRepeatOfChangedFile(t *testing.T) {
	cases := []struct {
		name   string
		before config.Step // run for two rounds
		edit   func(s *config.Step)
		status workflow.Status // after the next round
		rounds int             // rounds that ran in all
		error  string          // the run's error, when it failed
	}{
		{
			"rounds raised past the old cap",
			poll(doneAt(99), 3, config.AtCapFail),
			func(s *config.Step) { s.Repeat.Rounds = 10 },
			workflow.StatusWaiting, 3, "",
		},
		{
			"rounds lowered, continue",
			poll(doneAt(99), 30, config.AtCapContinue),
			func(s *config.Step) { s.Repeat.Rounds = 1 },
			workflow.StatusCompleted, 3, "",
		},
		{
			"rounds lowered, fail",
			poll(doneAt(99), 30, config.AtCapContinue),
			func(s *config.Step) { s.Repeat.Rounds, s.Repeat.AtCap = 2, config.AtCapFail },
			workflow.StatusFailed, 3, `step "poll" did not reach until in 3 rounds`,
		},
		{
			"until changed",
			poll(doneAt(99), 30, config.AtCapFail),
			func(s *config.Step) { s.Repeat.Until = cond.Cond{Field: "round", Equals: int64(3)} },
			workflow.StatusCompleted, 3, "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, count := t.TempDir(), filepath.Join(t.TempDir(), "count")
			tc.before.Run = append(tc.before.Run, count)
			c := &clock{now: t0}
			first := newEngine(t, dir, c, demo(tc.before), flow.Finish{})
			startOn(t, first, nil)
			tick(t, first)
			c.Add(time.Minute)
			tick(t, first)
			wantStatus(t, first, workflow.StatusWaiting)

			edited := tc.before
			repeat := *edited.Repeat
			edited.Repeat = &repeat
			tc.edit(&edited)
			second := newEngine(t, dir, c, demo(edited), flow.Finish{})
			c.Add(time.Minute)
			tick(t, second)
			in := wantStatus(t, second, tc.status)
			if in.Error != tc.error {
				t.Errorf("error %q, want %q", in.Error, tc.error)
			}
			wantRounds(t, second, tc.rounds)
			wantLines(t, count, tc.rounds)
		})
	}
	t.Run("every changed", func(t *testing.T) {
		dir := t.TempDir()
		before := poll(`echo '{"state":"running"}'`, 30, "")
		c := &clock{now: t0}
		first := newEngine(t, dir, c, demo(before), flow.Finish{})
		startOn(t, first, nil)
		tick(t, first)
		after := before
		after.Repeat = &config.Repeat{Until: untilDone, Every: time.Hour, Rounds: 30}
		second := newEngine(t, dir, c, demo(after), flow.Finish{})
		c.Add(time.Minute) // the pause under way keeps its end
		tick(t, second)
		if in := wantStatus(t, second, workflow.StatusWaiting); !in.WakeAt.Equal(
			c.Now().Add(time.Hour),
		) {
			t.Errorf(
				"wake at %v, want the new every from now, %v",
				in.WakeAt,
				c.Now().Add(time.Hour),
			)
		}
		wantRounds(t, second, 2)
	})
}

// TestRepeatThatEndedStaysEnded: a repeat that ended at its cap runs no
// round when its cap is raised later in the run.
func TestRepeatThatEndedStaysEnded(t *testing.T) {
	dir, count := t.TempDir(), filepath.Join(t.TempDir(), "count")
	steps := func(rounds int) config.Workflow {
		return demo(poll(doneAt(99), rounds, config.AtCapContinue, count), wait("ack", 0))
	}
	c := &clock{now: t0}
	first := newEngine(t, dir, c, steps(2), flow.Finish{})
	startOn(t, first, nil)
	tick(t, first)
	c.Add(time.Minute)
	tick(t, first)
	if in := wantStatus(t, first, workflow.StatusWaiting); in.Wait != "ack" {
		t.Fatalf("waits on %q, want ack", in.Wait)
	}

	second := newEngine(t, dir, c, steps(10), flow.Finish{})
	if err := second.Resume(runID, "ack", true); err != nil {
		t.Fatal(err)
	}
	tick(t, second)
	wantStatus(t, second, workflow.StatusCompleted)
	wantLines(t, count, 2)
	sameJSON(t, "steps.poll", output(t, second).Steps["poll"], running(2))
}

// tryLog is a flow.TryLog that keeps the records it gets.
type tryLog struct {
	mu   sync.Mutex
	recs []flow.TryRecord
}

func (l *tryLog) Record(rec flow.TryRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recs = append(l.recs, rec)
}

// tries returns step, round and try of each record, in order.
func (l *tryLog) tries() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, rec := range l.recs {
		out = append(out, fmt.Sprintf("%s round %d try %d", rec.Step, rec.Round, rec.Try))
	}
	return out
}

// engineWith returns an Engine over a FileStore in dir, with wc as its
// Config, that runs def as fc says.
func engineWith(
	t *testing.T, dir string, wc workflow.Config, def config.Workflow, fc flow.Config,
) *workflow.Engine {
	t.Helper()
	store, err := workflow.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := workflow.New(store, wc)
	if err := e.Register(def.Name, flow.New(def, fc)); err != nil {
		t.Fatal(err)
	}
	return e
}

// TestRoundEnvAndTryLog: a round's tries get FLOWS_ROUND beside the
// declared step's name, FLOWS_TRY counts the tries of the round, a failed
// try is tried again within its round after its backoff, and the try log
// holds the round. A step that does not repeat gets no FLOWS_ROUND, not
// even the service's own.
func TestRoundEnvAndTryLog(t *testing.T) {
	t.Setenv("FLOWS_ROUND", "99")
	script := `if [ "$FLOWS_ROUND" = 2 ] && [ "$FLOWS_TRY" = 1 ]; then exit 1; fi; ` +
		`state=running; if [ "$FLOWS_ROUND" -ge 2 ]; then state=done; fi; ` +
		`printf '{"state":"%s","step":"%s","round":%s,"try":%s}' ` +
		`"$state" "$FLOWS_STEP" "$FLOWS_ROUND" "$FLOWS_TRY"`
	p := poll(script, 30, "")
	p.Tries, p.Backoff = 2, []time.Duration{30 * time.Second}
	def := demo(p, sh("plain", `printf '%s' "${FLOWS_ROUND-unset}"`))
	log := &tryLog{}
	c := &clock{now: t0}
	e := engineWith(t, t.TempDir(), workflow.Config{Now: c.Now}, def, flow.Config{Log: log})
	startOn(t, e, nil)
	tick(t, e)
	c.Add(time.Minute)
	tick(t, e)
	if in := wantStatus(t, e, workflow.StatusWaiting); !in.WakeAt.Equal(
		c.Now().Add(30 * time.Second),
	) {
		t.Fatalf("wake at %v after a failed try, want the backoff, 30s on", in.WakeAt)
	}
	wantRounds(t, e, 1)
	c.Add(30 * time.Second)
	tick(t, e)
	wantStatus(t, e, workflow.StatusCompleted)
	out := output(t, e)
	sameJSON(t, "steps.poll", out.Steps["poll"], `{"state":"done","step":"poll","round":2,"try":2}`)
	sameJSON(t, "steps.plain", out.Steps["plain"], `"unset"`)
	want := []string{
		"poll round 1 try 1", "poll round 2 try 1", "poll round 2 try 2", "plain round 0 try 1",
	}
	if got := log.tries(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("try log = %q, want %q", got, want)
	}
}

// TestRoundOutOfTriesFailsTheRun: a round whose tries run out fails the
// run with an error that names the round, and Finish.Failed gets the
// declared step.
func TestRoundOutOfTriesFailsTheRun(t *testing.T) {
	script := `if [ "$FLOWS_ROUND" = 2 ]; then echo boom >&2; exit 3; fi; echo '{"state":"running"}'`
	rec := &failRecorder{}
	c := &clock{now: t0}
	e := newEngine(t, t.TempDir(), c, demo(poll(script, 30, "")), flow.Finish{Failed: rec.failed})
	startOn(t, e, nil)
	tick(t, e)
	c.Add(time.Minute)
	tick(t, e)
	in := wantStatus(t, e, workflow.StatusFailed)
	if !strings.Contains(in.Error, `step "poll#2" failed`) ||
		!strings.Contains(in.Error, "exit code 3") {
		t.Errorf("error %q, want poll#2's exit code", in.Error)
	}
	if len(rec.tries) != 1 || rec.tries[0].Step != "poll" ||
		!strings.Contains(rec.tries[0].Error, "boom") {
		t.Errorf("Failed got %+v, want one call for poll with the round's error", rec.tries)
	}
	wantRounds(t, e, 1)
	if _, ok := output(t, e).Steps["poll"]; ok {
		t.Error("steps.poll is set, want no result for a repeat that failed")
	}
}

// TestRepeatCancelDuringThePause: a run cancelled while it sleeps between
// rounds runs no round again and no Finish.Failed.
func TestRepeatCancelDuringThePause(t *testing.T) {
	count := filepath.Join(t.TempDir(), "count")
	rec := &failRecorder{}
	c := &clock{now: t0}
	e := newEngine(t, t.TempDir(), c, demo(poll(doneAt(99), 30, "", count)),
		flow.Finish{Failed: rec.failed})
	startOn(t, e, nil)
	tick(t, e)
	wantStatus(t, e, workflow.StatusWaiting)
	if err := e.Cancel(runID, "stop"); err != nil {
		t.Fatal(err)
	}
	c.Add(time.Hour)
	tick(t, e)
	wantStatus(t, e, workflow.StatusCancelled)
	wantLines(t, count, 1)
	if len(rec.tries) != 0 {
		t.Errorf("Failed ran %d times for a cancelled run, want 0", len(rec.tries))
	}
}

// TestRoundTriesReachTheGate: each try of each round is a try the
// engine's gate (the limiter) is asked about, by the round's name; a hold
// uses no try; a skipped step's command is never asked about, only its
// condition, whose "_" the limiter skips.
func TestRoundTriesReachTheGate(t *testing.T) {
	count := filepath.Join(t.TempDir(), "count")
	c := &clock{now: t0}
	var (
		mu    sync.Mutex
		asked []string
		held  bool
	)
	gate := func(try workflow.Try) (time.Time, string) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, try.Step+"/"+strconv.Itoa(try.Attempt))
		if try.Step == "poll#2" && !held {
			held = true
			return c.Now().Add(30 * time.Second), "limit"
		}
		return time.Time{}, ""
	}
	def := demo(poll(doneAt(2), 30, "", count),
		gated(sh("skip", "true"), false, cond.Cond{Input: true, Field: "go"}))
	e := engineWith(t, t.TempDir(), workflow.Config{Now: c.Now, Gate: gate}, def, flow.Config{})
	startOn(t, e, nil)
	tick(t, e)
	c.Add(time.Minute)
	tick(t, e)
	if in := wantStatus(t, e, workflow.StatusWaiting); in.Held != "limit" {
		t.Fatalf("held = %q, want the gate's hold", in.Held)
	}
	c.Add(30 * time.Second)
	tick(t, e)
	wantStatus(t, e, workflow.StatusCompleted)
	wantLines(t, count, 2)
	mu.Lock()
	defer mu.Unlock()
	want := "_shape/1|poll#1/1|poll#2/1|poll#2/1|_if.skip/1"
	if got := strings.Join(asked, "|"); got != want {
		t.Errorf("the gate was asked about %s, want %s", got, want)
	}
}

// TestWhenAndUnless: a step runs when its when holds, or its unless does
// not; else it is skipped, runs nothing, and its result is Skipped, which
// a later condition reads like any result.
func TestWhenAndUnless(t *testing.T) {
	ok := func(v bool) config.Step { return sh("a", fmt.Sprintf(`echo '{"ok":%t}'`, v)) }
	aOK := cond.Cond{Step: "a", Field: "ok", Equals: true}
	inputGo := cond.Cond{Input: true, Field: "data.go", Equals: true}
	ran := `"ran"`
	cases := []struct {
		name  string
		input string
		steps []config.Step // b counts its runs
		want  map[string]string
	}{
		{
			"when holds", `{}`,
			[]config.Step{ok(true), gated(config.Step{}, false, aOK)},
			map[string]string{"a": `{"ok":true}`, "b": ran},
		},
		{
			"when does not hold", `{}`,
			[]config.Step{ok(false), gated(config.Step{}, false, aOK)},
			map[string]string{"a": `{"ok":false}`, "b": flow.Skipped},
		},
		{
			"unless holds", `{}`,
			[]config.Step{ok(true), gated(config.Step{}, true, aOK)},
			map[string]string{"a": `{"ok":true}`, "b": flow.Skipped},
		},
		{
			"unless does not hold", `{}`,
			[]config.Step{ok(false), gated(config.Step{}, true, aOK)},
			map[string]string{"a": `{"ok":false}`, "b": ran},
		},
		{
			"when on the input", `{"data":{"go":true}}`,
			[]config.Step{gated(config.Step{}, false, inputGo)},
			map[string]string{"b": ran},
		},
		{
			"when on a missing input field", `{"data":{}}`,
			[]config.Step{gated(config.Step{}, false, inputGo)},
			map[string]string{"b": flow.Skipped},
		},
		{
			"a skip carries forward to a when", `{}`,
			[]config.Step{gated(ok(true), false, inputGo), gated(config.Step{}, false, aOK)},
			map[string]string{"a": flow.Skipped, "b": flow.Skipped},
		},
		{
			"an unless on a skipped step holds", `{}`,
			[]config.Step{gated(ok(true), false, inputGo), gated(config.Step{}, true, aOK)},
			map[string]string{"a": flow.Skipped, "b": ran},
		},
		{
			"a when on the skipped marker holds", `{}`,
			[]config.Step{
				gated(ok(true), false, inputGo),
				gated(config.Step{}, false, cond.Cond{Step: "a", Field: "skipped"}),
			},
			map[string]string{"a": flow.Skipped, "b": ran},
		},
		{
			"a skipped wait", `{}`,
			[]config.Step{gated(wait("a", 0), false, inputGo), gated(config.Step{}, true, aOK)},
			map[string]string{"a": flow.Skipped, "b": ran},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			count := filepath.Join(t.TempDir(), "count")
			steps := tc.steps
			b := sh("b", countScript(`echo '"ran"'`), count)
			b.Gate = steps[len(steps)-1].Gate
			steps[len(steps)-1] = b
			e, _ := startRun(t, demo(steps...), rawJSON(tc.input))
			tick(t, e)
			wantStatus(t, e, workflow.StatusCompleted)
			out := output(t, e)
			if len(out.Steps) != len(tc.want) {
				t.Errorf("steps = %v, want %d", out.Steps, len(tc.want))
			}
			for name, want := range tc.want {
				sameJSON(t, "steps."+name, out.Steps[name], want)
			}
			if tc.want["b"] == ran {
				wantLines(t, count, 1)
			} else {
				wantLines(t, count, 0)
			}
		})
	}
}

// rawJSON is a run input that encodes as the JSON text it holds.
type rawJSON string

func (j rawJSON) MarshalJSON() ([]byte, error) { return []byte(j), nil }

// TestConditionOnARepeat: a condition on a repeat reads its last round's
// result.
func TestConditionOnARepeat(t *testing.T) {
	def := demo(poll(doneAt(2), 30, ""),
		gated(sh("fetch", `echo '"fetched"'`), false, cond.Cond{Step: "poll", Field: "ok"}))
	def.Steps[0].Run = append(def.Steps[0].Run, filepath.Join(t.TempDir(), "count"))
	e, c := startRun(t, def, nil)
	tick(t, e)
	c.Add(time.Minute)
	tick(t, e)
	wantStatus(t, e, workflow.StatusCompleted)
	sameJSON(t, "steps.fetch", output(t, e).Steps["fetch"], `"fetched"`)
}

// TestConditionIsDecidedOnce: a skip is saved, so a step skipped before a
// change of its condition stays skipped and never runs.
func TestConditionIsDecidedOnce(t *testing.T) {
	dir, count := t.TempDir(), filepath.Join(t.TempDir(), "count")
	steps := func(equals bool) config.Workflow {
		b := gated(sh("b", countScript(`echo '"ran"'`), count), false,
			cond.Cond{Input: true, Field: "go", Equals: equals})
		return demo(b, wait("ack", 0))
	}
	c := &clock{now: t0}
	first := newEngine(t, dir, c, steps(true), flow.Finish{})
	startOn(t, first, map[string]bool{"go": false})
	tick(t, first)
	wantStatus(t, first, workflow.StatusWaiting)

	second := newEngine(t, dir, c, steps(false), flow.Finish{})
	if err := second.Resume(runID, "ack", true); err != nil {
		t.Fatal(err)
	}
	tick(t, second)
	wantStatus(t, second, workflow.StatusCompleted)
	sameJSON(t, "steps.b", output(t, second).Steps["b"], flow.Skipped)
	wantLines(t, count, 0)
}

// TestShapeOfRepeatsAndConditions: a repeat's kind is repeat, a condition
// adds "?", and a file with neither hashes as before both. What a repeat
// or condition holds is not in the shape; whether a step has one is.
func TestShapeOfRepeatsAndConditions(t *testing.T) {
	plain := demo(sh("a", "true"), wait("b", 0))
	sum := sha256.Sum256([]byte("run:a,wait:b"))
	if got, want := flow.ShapeOf(plain), (flow.Shape{
		Hash: hex.EncodeToString(sum[:6]), Steps: "run:a,wait:b",
	}); got != want {
		t.Errorf("shape of a file with no repeat or condition = %+v, want %+v", got, want)
	}

	onA := cond.Cond{Step: "a", Field: "ok", Equals: true}
	full := demo(sh("a", "true"), poll("true", 30, ""),
		gated(sh("fetch", "true"), false, onA), gated(wait("ack", 0), true, onA),
		gated(poll("true", 5, ""), false, onA))
	full.Steps[4].Name = "again"
	if got, want := flow.ShapeOf(full).Steps,
		"run:a,repeat:poll,run?:fetch,wait?:ack,repeat?:again"; got != want {
		t.Errorf("shape = %q, want %q", got, want)
	}

	step := func() config.Step { return gated(poll("true", 30, ""), false, onA) }
	cases := []struct {
		name string
		edit func(s *config.Step)
		same bool
	}{
		{"rounds", func(s *config.Step) { s.Repeat.Rounds = 1000 }, true},
		{"every", func(s *config.Step) { s.Repeat.Every = time.Hour }, true},
		{"at_cap", func(s *config.Step) { s.Repeat.AtCap = config.AtCapContinue }, true},
		{"until equals", func(s *config.Step) { s.Repeat.Until.Equals = "finished" }, true},
		{"until field", func(s *config.Step) { s.Repeat.Until.Field = "status" }, true},
		{"when equals", func(s *config.Step) { s.Gate.Cond.Equals = false }, true},
		{"when on the input", func(s *config.Step) {
			s.Gate.Cond = cond.Cond{Input: true, Field: "data.ok"}
		}, true},
		{"argv, tries, timeout", func(s *config.Step) {
			s.Run, s.Tries, s.Timeout = []string{"/bin/true"}, 9, time.Hour
		}, true},
		{"repeat removed", func(s *config.Step) { s.Repeat = nil }, false},
		{"condition removed", func(s *config.Step) { s.Gate = nil }, false},
	}
	before := flow.ShapeOf(demo(sh("a", "true"), step()))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := step()
			repeat, gate := *s.Repeat, *s.Gate
			s.Repeat, s.Gate = &repeat, &gate
			tc.edit(&s)
			after := flow.ShapeOf(demo(sh("a", "true"), s))
			if (after == before) != tc.same {
				t.Errorf("shape %q, was %q; want the same: %t", after.Steps, before.Steps, tc.same)
			}
		})
	}
	added := []config.Step{poll("true", 30, ""), gated(sh("poll", "true"), false, onA)}
	for _, s := range added {
		if flow.ShapeOf(demo(sh("a", "true"), sh("poll", "true"))) ==
			flow.ShapeOf(demo(sh("a", "true"), s)) {
			t.Errorf(
				"adding a repeat or a condition left the shape %q",
				flow.ShapeOf(demo(s)).Steps,
			)
		}
	}
}

// TestAddedConditionFailsARunUnderWay: adding a when to a step fails an
// unfinished run with the steps-changed error, before any command.
func TestAddedConditionFailsARunUnderWay(t *testing.T) {
	dir, count := t.TempDir(), filepath.Join(t.TempDir(), "count")
	after := sh("after", countScript("true"), count)
	c := &clock{now: t0}
	first := newEngine(t, dir, c, demo(wait("ack", 0), after), flow.Finish{})
	startOn(t, first, nil)
	tick(t, first)
	wantStatus(t, first, workflow.StatusWaiting)

	edited := gated(after, false, cond.Cond{Step: "ack", Field: "ok"})
	second := newEngine(t, dir, c, demo(wait("ack", 0), edited), flow.Finish{})
	if err := second.Resume(runID, "ack", true); err != nil {
		t.Fatal(err)
	}
	tick(t, second)
	in := wantStatus(t, second, workflow.StatusFailed)
	want := "(was wait:ack,run:after; now wait:ack,run?:after)"
	if !strings.Contains(in.Error, want) {
		t.Errorf("error %q does not hold %q", in.Error, want)
	}
	wantLines(t, count, 0)
}

// TestRepeatStateStaysBounded: over the rounds of a repeat the state
// document grows by the digits of the round count alone, and the run file
// by a small entry per round, not by each round's result; so a repeat of
// config.MaxRounds rounds stays near MaxRounds entries of that size. It
// runs 100 rounds, not MaxRounds: the engine writes the whole run file on
// each save, so the test's time grows with the square of its rounds. 100
// take under a second under -race, and 1000 most of a minute, too slow
// even outside -short.
func TestRepeatStateStaysBounded(t *testing.T) {
	const rounds = 100
	result := `{"state":"running","pad":"` + strings.Repeat("x", 1000) + `"}`
	s := config.Step{
		Name: "poll", Kind: config.StepRun, Run: []string{"/bin/echo", result},
		Tries: 1, Timeout: 10 * time.Second,
		Repeat: &config.Repeat{
			Until: untilDone, Every: time.Second, Rounds: rounds, AtCap: config.AtCapContinue,
		},
	}
	// A store in memory: a FileStore's syncs would take most of a minute.
	store := &memStore{runs: map[string][]byte{}}
	c := &clock{now: t0}
	e := workflow.New(store, workflow.Config{Now: c.Now})
	if err := e.Register("demo", flow.New(demo(s), flow.Config{})); err != nil {
		t.Fatal(err)
	}
	startOn(t, e, nil)
	var firstDoc, firstFile int
	for n := 1; n <= rounds; n++ {
		if status, err := e.Advance(context.Background(), runID); err != nil {
			t.Fatalf("round %d: %q, %v", n, status, err)
		}
		c.Add(time.Second)
		switch n {
		case 1:
			firstDoc, firstFile = len(info(t, e).Output), store.size(runID)
		case rounds - 1:
			doc, file := len(info(t, e).Output), store.size(runID)
			if grew := doc - firstDoc; grew > 3 {
				t.Errorf("the state document grew %d bytes over %d rounds, want the digits alone",
					grew, n-1)
			}
			// A round adds two entries, its step and its pause: about 200
			// bytes as the engine indents the run file. A round's result
			// would add its 1 KB.
			per := (file - firstFile) / (n - 1)
			if per > 256 {
				t.Errorf("the run file grew %d bytes per round, want at most 256", per)
			}
			t.Logf("after %d rounds: state document %d bytes, run file %d bytes, %d per round, "+
				"about %d KB at %d rounds", n, doc, file, per,
				(firstFile+per*config.MaxRounds)>>10, config.MaxRounds)
		}
	}
	wantStatus(t, e, workflow.StatusCompleted)
	wantRounds(t, e, rounds)
	sameJSON(t, "steps.poll", output(t, e).Steps["poll"], result)
}

// memStore is a workflow.Store in memory.
type memStore struct {
	mu   sync.Mutex
	runs map[string][]byte
}

func (s *memStore) Load(id string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.runs[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", workflow.ErrNotFound, id)
	}
	return slices.Clone(data), nil
}

func (s *memStore) Save(id string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs[id] = slices.Clone(data)
	return nil
}

func (s *memStore) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.runs, id)
	return nil
}

func (s *memStore) List() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(maps.Keys(s.runs)), nil
}

// size returns the size of the saved run id.
func (s *memStore) size(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.runs[id])
}
