package evalbatch

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
)

func TestRunID(t *testing.T) {
	// kit/workflow's run id rule.
	valid := regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	long := strings.Repeat("x", 300)

	// A round keeps its id from run to run, so a rerun finds its saved run.
	// Round 1 keeps the id a run directory from before rounds holds.
	j := Job{Parts: []string{"haiku55", "belt-validmode"}, Rep: 1}
	const round1 = "haiku55.belt-validmode.r1-ad17c7fbbbeb20ba"
	if got := j.RunID(1); got != round1 {
		t.Errorf("RunID round 1 = %q, want %q", got, round1)
	}
	const round2 = round1 + ".round2"
	if got := j.RunID(2); got != round2 {
		t.Errorf("RunID round 2 = %q, want %q", got, round2)
	}

	type key struct {
		model, caseID string
		rep, round    int
	}
	for _, pair := range [][2]key{
		{{"haiku55", "Case", 1, 1}, {"haiku55", "case", 1, 1}},         // case only
		{{"haiku55", "a.b", 1, 1}, {"haiku55", "a-b", 1, 1}},           // separator character
		{{"a.b", "c", 1, 1}, {"a", "b.c", 1, 1}},                       // separator place
		{{"haiku 55", "c", 1, 1}, {"haiku_55", "c", 1, 1}},             // a byte ids cannot hold
		{{"haiku55", "c", 1, 1}, {"haiku55", "c", 2, 1}},               // rep
		{{"haiku55", long + "a", 1, 1}, {"haiku55", long + "b", 1, 1}}, // past the length cap
		{{"haiku55", "c", 1, 1}, {"haiku55", "c", 1, 2}},               // round
		{{"haiku55", "c", 1, 2}, {"haiku55", "c", 1, 3}},               // later round
		{{"haiku55", "c", 1, 2}, {"haiku55", "c", 2, 1}},               // rep and round
		{{"haiku55", long, 1, 2}, {"haiku55", long, 1, 12}},            // round past the length cap
	} {
		var ids [2]string
		for i, k := range pair {
			ids[i] = Job{Parts: []string{k.model, k.caseID}, Rep: k.rep}.RunID(k.round)
			if !valid.MatchString(ids[i]) {
				t.Errorf("RunID(%+v) = %q, not a valid run id", k, ids[i])
			}
		}
		if ids[0] == ids[1] {
			t.Errorf("RunID(%+v) and RunID(%+v) are both %q", pair[0], pair[1], ids[0])
		}
	}
	if id := (Job{Parts: []string{"-arm", "case"}, Rep: 1}).RunID(1); !valid.MatchString(id) {
		t.Errorf("RunID with a leading dash = %q, not a valid run id", id)
	}
}

// fakeFinder holds runs by id, for jobRounds and planRound.
type fakeFinder struct {
	runs map[string]workflow.Info
	err  error // every Find fails with it when set
}

func (f fakeFinder) Find(id string) (workflow.Info, bool, error) {
	if f.err != nil {
		return workflow.Info{}, false, f.err
	}
	in, ok := f.runs[id]
	return in, ok, nil
}

// roundsOf is a finder that holds runs as rounds 1, 2, ... of j.
func roundsOf(j Job, runs ...workflow.Info) fakeFinder {
	f := fakeFinder{runs: map[string]workflow.Info{}}
	for i, in := range runs {
		in.ID = j.RunID(i + 1)
		f.runs[in.ID] = in
	}
	return f
}

func testJob() Job { return Job{Parts: []string{"haiku55", "alpha"}, Rep: 2} }

func TestJobRounds(t *testing.T) {
	j := testJob()
	running := workflow.Info{Status: workflow.StatusRunning}
	done := workflow.Info{Status: workflow.StatusCompleted}
	for _, tc := range []struct {
		name string
		f    fakeFinder
		want []workflow.Status
	}{
		{"no round", roundsOf(j), nil},
		{"round 1", roundsOf(j, running), []workflow.Status{workflow.StatusRunning}},
		{"rounds 1 and 2", roundsOf(j, done, running), []workflow.Status{
			workflow.StatusCompleted, workflow.StatusRunning,
		}},
		{"another job's rounds", roundsOf(Job{Parts: j.Parts, Rep: 1}, done), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs, err := jobRounds(tc.f, j)
			if err != nil {
				t.Fatal(err)
			}
			var got []workflow.Status
			for i, in := range runs {
				if want := j.RunID(i + 1); in.ID != want {
					t.Errorf("round %d is run %s, want %s", i+1, in.ID, want)
				}
				got = append(got, in.Status)
			}
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("jobRounds = %v, want %v", got, tc.want)
			}
		})
	}
	fault := errors.New("disk gone")
	if _, err := jobRounds(fakeFinder{err: fault}, j); !errors.Is(err, fault) {
		t.Errorf("jobRounds on a failing store returned %v, want %v", err, fault)
	}
}

// errorField is an ErrorRow for saved values of the form {"error": ...}.
func errorField(saved json.RawMessage) (bool, error) {
	var v struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(saved, &v); err != nil {
		return false, err
	}
	return v.Error != "", nil
}

func TestPlanRound(t *testing.T) {
	saved := func(s string) workflow.Info {
		return workflow.Info{Status: workflow.StatusCompleted, Output: json.RawMessage(s)}
	}
	var (
		result  = saved(`{"answer":"an answer"}`)
		errRow  = saved(`{"error":"http-400"}`)
		failed  = workflow.Info{Status: workflow.StatusFailed, Error: "boom"}
		running = workflow.Info{Status: workflow.StatusRunning}
	)
	for _, tc := range []struct {
		name      string
		runs      []workflow.Info
		maxRounds int
		round     int
		state     roundState
		standing  int // the round that stands for the job; 0 for none
	}{
		{"no round", nil, 3, 1, roundToAsk, 0},
		{"round 1 cut short", []workflow.Info{running}, 3, 1, roundToAsk, 0},
		{"round 1 gave a result", []workflow.Info{result}, 3, 1, roundDone, 0},
		{"round 1 gave an error row", []workflow.Info{errRow}, 3, 2, roundRetry, 1},
		{"round 1 failed", []workflow.Info{failed}, 3, 2, roundRetry, 1},
		{"round 2 cut short", []workflow.Info{errRow, running}, 3, 2, roundToAsk, 1},
		{"round 2 gave a result", []workflow.Info{errRow, result}, 3, 2, roundDone, 0},
		{"error at the cap", []workflow.Info{errRow, errRow, errRow}, 3, 3, roundCapped, 0},
		{"cap lowered", []workflow.Info{errRow, errRow}, 1, 2, roundCapped, 0},
		{"one round", []workflow.Info{errRow}, 1, 1, roundCapped, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := job{Job: testJob()}
			state, err := planRound(roundsOf(j.Job, tc.runs...), &j, tc.maxRounds, errorField)
			if err != nil {
				t.Fatal(err)
			}
			if state != tc.state || j.round != tc.round {
				t.Errorf("planRound = state %d round %d, want state %d round %d",
					state, j.round, tc.state, tc.round)
			}
			if want := j.RunID(tc.round); j.id != want {
				t.Errorf("job id %s, want %s", j.id, want)
			}
			if j.standing.Round != tc.standing {
				t.Errorf("standing round %d, want %d (0 for none)", j.standing.Round, tc.standing)
			}
		})
	}

	j := job{Job: testJob()}
	_, err := planRound(roundsOf(j.Job, saved(`not json`)), &j, 3, errorField)
	if err == nil || !strings.Contains(err.Error(), j.RunID(1)) {
		t.Errorf(
			"planRound over an unreadable result returned %v, want an error naming %s",
			err,
			j.RunID(1),
		)
	}
}

func TestBatchJSON(t *testing.T) {
	type def struct {
		Prompt string            `json:"prompt"`
		Reps   int               `json:"reps"`
		Arms   map[string]string `json:"arms"`
	}
	started := time.Date(2026, 12, 11, 9, 30, 0, 123, time.UTC)
	got, err := batchJSON(def{Prompt: "p1", Reps: 2, Arms: map[string]string{"a": "b"}}, started)
	if err != nil {
		t.Fatal(err)
	}
	// The same bytes as the caller's struct with started as its last field.
	want, err := json.MarshalIndent(struct {
		def
		Started time.Time `json:"started"`
	}{def{Prompt: "p1", Reps: 2, Arms: map[string]string{"a": "b"}}, started}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("batchJSON =\n%s\nwant\n%s", got, want)
	}
	if got, err := batchJSON(struct{}{}, started); err != nil ||
		string(got) != "{\n  \"started\": \"2026-12-11T09:30:00.000000123Z\"\n}" {
		t.Errorf("batchJSON of an empty fingerprint = %s, %v", got, err)
	}
	for _, bad := range []any{nil, []string{"a"}, map[string]any{"started": 1}} {
		if _, err := batchJSON(bad, started); err == nil {
			t.Errorf("batchJSON(%v) went ahead, want a refusal", bad)
		}
	}
}
