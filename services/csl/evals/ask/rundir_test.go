package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mad01/thismoon/kit/evalbatch"
	"github.com/mad01/thismoon/services/csl/internal/ask"
)

func TestCheckResume(t *testing.T) {
	twoFiles := testCorpus()
	twoFiles.Files = append(
		twoFiles.Files,
		CorpusFile{Path: "pkg/b.go", lines: []string{"package pkg"}},
	)
	question := "What does alpha define?"
	base := func() batchDef {
		return batchDef{
			Prompt: "p1", Via: "fake", Reps: 2,
			Messages: map[string]caseMessage{
				"alpha": messageOf(testCase(t, "alpha", question), twoFiles),
			},
			Arms: map[string]string{"haiku55": "claude-haiku-5-5 at default effort"},
		}
	}
	for _, tc := range []struct {
		name   string
		change func(d *batchDef)
		want   string // the change named; "" for a batch that resumes
	}{
		{"same", func(*batchDef) {}, ""},
		{"more reps, a case and an arm added", func(d *batchDef) {
			d.Reps = 3
			d.Messages["beta"] = caseMessage{Hash: "b"}
			d.Arms["sonnet55"] = "claude-sonnet-5-5 at default effort"
		}, ""},
		{"prompt", func(d *batchDef) { d.Prompt = "p2" }, "the worker prompt is p2, was p1"},
		{
			"arm redefined", func(d *batchDef) { d.Arms["haiku55"] = "claude-haiku-5-5 at low effort" },
			"arm haiku55: it is claude-haiku-5-5 at low effort, was claude-haiku-5-5 at default effort",
		},
		{"files reordered", func(d *batchDef) {
			reordered := Corpus{Files: []CorpusFile{twoFiles.Files[1], twoFiles.Files[0]}}
			d.Messages["alpha"] = messageOf(testCase(t, "alpha", question), reordered)
		}, "case alpha: its search returned other files: the same files in another order"},
		{"file lost", func(d *batchDef) {
			d.Messages["alpha"] = messageOf(testCase(t, "alpha", question), testCorpus())
		}, "case alpha: its search returned other files: lost pkg/b.go"},
		{"message format", func(d *batchDef) {
			m := d.Messages["alpha"]
			m.Hash = "another"
			d.Messages["alpha"] = m
		}, "case alpha: its message is built another way"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := base()
			tc.change(&now)
			got := strings.Join(checkResume(base(), now), "; ")
			if got != tc.want {
				t.Errorf("checkResume = %q, want %q", got, tc.want)
			}
		})
	}
}

// writeLegacyBatch writes tb's batch.json in the form the code before
// message fingerprints wrote: one hash per case over its message and its
// grading fields.
func writeLegacyBatch(t *testing.T, tb *testBatch) {
	t.Helper()
	cases := map[string]string{}
	for _, c := range tb.cases {
		cases[c.ID] = legacyCaseHash(c, tb.corpora[c.ID])
	}
	arms, err := selectArms(tb.opts.armIDs)
	if err != nil {
		t.Fatal(err)
	}
	armDefs := map[string]string{}
	for _, a := range arms {
		armDefs[a.ID] = fmt.Sprintf("%s at %s effort", a.Model, cmp.Or(a.Effort, "default"))
	}
	legacy := map[string]any{
		"prompt": promptHash(), "via": "fake", "reps": tb.opts.reps, "cases": cases, "arms": armDefs,
	}
	if err := writeJSON(filepath.Join(tb.opts.outDir, "batch.json"), legacy); err != nil {
		t.Fatal(err)
	}
}

// TestRunBatchResumesLegacyBatch: a run directory whose batch.json is from
// before message fingerprints resumes while its cases are unchanged, and
// is refused, saying it cannot tell message from grading, once a pattern
// changed.
func TestRunBatchResumesLegacyBatch(t *testing.T) {
	fake := newFakeLLM("only")
	tb := newTestBatch(t, fake)
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	want, _ := readResults(t, tb.opts.outDir)

	writeLegacyBatch(t, tb)
	calls := fake.callCount()
	if err := tb.run(context.Background()); err != nil {
		t.Fatalf("resume of a legacy batch returned %v", err)
	}
	if n := fake.callCount() - calls; n != 0 {
		t.Errorf("resume of a finished legacy batch called the fake %d times", n)
	}
	rows, _ := readResults(t, tb.opts.outDir)
	if fmt.Sprint(rows) != fmt.Sprint(want) {
		t.Errorf("resume of a legacy batch changed the rows:\n got %+v\nwant %+v", rows, want)
	}

	writeLegacyBatch(t, tb)
	tb.cases = withExpected(t, tb.cases, `\bnever said\b`)
	err := tb.run(context.Background())
	if err == nil ||
		!strings.Contains(err.Error(), "case alpha: its message or its grading changed") {
		t.Errorf(
			"resume of an edited legacy batch returned %v, want a refusal naming case alpha",
			err,
		)
	}
}

// TestRunResultReadsLegacyRow: the graded row a run from before callRecord
// saved is read as its call, not an error row, which grades back to the
// same row, and grades again with an edited case.
func TestRunResultReadsLegacyRow(t *testing.T) {
	j := job{
		c: testCase(t, "alpha", "What does alpha define?"), corpus: testCorpus(),
		arm: Arm{ID: "haiku55", Model: "claude-haiku-5-5"}, rep: 1,
	}
	answer := fakeAnswer("old", j.arm.Model)
	legacy := Row{
		ID: j.c.ID, Split: j.c.Split, Variant: j.arm.ID, Via: "fake", Rep: j.rep,
		Answer: answer, Grade: grade(j.c, j.corpus, answer),
		CorpusFiles: len(
			j.corpus.Files,
		), CorpusLines: j.corpus.Lines(), CorpusChars: j.corpus.Bytes(),
		Model: j.arm.Model, PromptTokens: 1000, CompletionTokens: 50, ReasoningTokens: 7,
		CostUSD:   ask.CostUSD(j.arm.Model, 1000, 50),
		LatencyMS: 25, Attempts: 2, Trace: "traces/haiku55__alpha__rep1.json",
	}
	data, err := json.Marshal(jobResult{Row: &legacy})
	if err != nil {
		t.Fatal(err)
	}
	if isErr, err := isErrorRow(data); err != nil || isErr {
		t.Fatalf("isErrorRow of a legacy row = %v, %v; want a result", isErr, err)
	}
	res, err := resultOf(j, evalbatch.Result{Round: 1, Output: data})
	if err != nil {
		t.Fatal(err)
	}
	if res.Call == nil {
		t.Fatalf("runResult of a legacy row = %+v, want its call", res)
	}
	b := &batch{via: "fake"}
	if got, want := rowJSON(t, b.row(j, *res.Call)), rowJSON(t, legacy); got != want {
		t.Errorf("legacy row read back:\n got %s\nwant %s", got, want)
	}
	j.c = testCaseExpecting(t, "alpha", j.c.Question, `\bnever said\b`)
	if g := b.row(j, *res.Call).Grade; g.Pass {
		t.Errorf("legacy row graded with an edited pattern: %+v, want a fail", g)
	}
}

// TestResultOfFailedRun: a round whose run failed is an error row of class
// "workflow" with the engine's reason and the rounds the job finished.
func TestResultOfFailedRun(t *testing.T) {
	j := job{c: Case{ID: "alpha"}, arm: Arm{ID: "haiku55"}, rep: 2}
	res, err := resultOf(j, evalbatch.Result{Round: 2, Fault: "panic: provider client broke"})
	if err != nil {
		t.Fatal(err)
	}
	want := ErrRow{
		ID: "alpha", Variant: "haiku55", Rep: 2, Class: "workflow",
		Error: "panic: provider client broke", Rounds: 2,
	}
	if res.Call != nil || res.Err == nil || *res.Err != want {
		t.Errorf("resultOf a failed run = %+v, want error row %+v", res, want)
	}
}

func readMeta(t *testing.T, dir string) runMeta {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	var meta runMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatal(err)
	}
	return meta
}

// TestRunBatchKeepsFirstStart: run.json reports when the first invocation
// started, and when the latest resumed it.
func TestRunBatchKeepsFirstStart(t *testing.T) {
	fake := newFakeLLM("only")
	tb := newTestBatch(t, fake)
	tb.opts.reps = 1
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := readMeta(t, tb.opts.outDir)
	if first.Resumed != nil {
		t.Errorf("first run.json has resumed %v, want none", first.Resumed)
	}

	tb.opts.reps = 2
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	second := readMeta(t, tb.opts.outDir)
	if !second.Started.Equal(first.Started) {
		t.Errorf(
			"resumed run.json started %v, want the first start %v",
			second.Started,
			first.Started,
		)
	}
	if second.Resumed == nil || !second.Resumed.After(first.Finished) {
		t.Errorf("resumed run.json has resumed %v, want a time after the first run finished %v",
			second.Resumed, first.Finished)
	}
}
