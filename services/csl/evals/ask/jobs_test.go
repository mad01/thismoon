package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/evalbatch"
	"github.com/mad01/thismoon/kit/llm"
	"github.com/mad01/thismoon/kit/progstatus"
	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/csl/internal/ask"
)

// The fake backend's usage block, the same on every call.
const (
	fakePromptTokens     = 1000
	fakeCompletionTokens = 50
	fakeLatency          = 25 * time.Millisecond
)

// fakeLLM stands in for every kit/llm backend: it answers at once, counts
// the calls, and never touches the network.
type fakeLLM struct {
	name   string // the backend name a run records
	failOn string // a call whose message holds this fails with status 400
	// onCall runs as the n-th call starts. An error it returns is the
	// call's, as if the call died before it had a response.
	onCall func(ctx context.Context, n int) error

	mu    sync.Mutex
	tag   string // starts every answer, so a test can tell which run asked
	calls int
}

func newFakeLLM(tag string) *fakeLLM { return &fakeLLM{name: "fake", tag: tag} }

func (f *fakeLLM) selectBackend(opts llm.Options) (llm.Backend, error) {
	return fakeBackend{f: f, opts: opts}, nil
}

func (f *fakeLLM) setTag(tag string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tag = tag
}

func (f *fakeLLM) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func fakeAnswer(tag, model string) string { return tag + ": the answer, from " + model }

type fakeBackend struct {
	f    *fakeLLM
	opts llm.Options
}

func (b fakeBackend) Name() string  { return b.f.name }
func (b fakeBackend) Model() string { return b.opts.Model }

func (b fakeBackend) Complete(ctx context.Context, _, user string) (string, error) {
	b.f.mu.Lock()
	b.f.calls++
	n, tag := b.f.calls, b.f.tag
	b.f.mu.Unlock()
	if b.f.onCall != nil {
		if err := b.f.onCall(ctx, n); err != nil {
			return "", err
		}
	}
	info := llm.CallInfo{
		Model: b.opts.Model, PromptTokens: fakePromptTokens, CompletionTokens: fakeCompletionTokens,
		Status: http.StatusOK, Latency: fakeLatency,
	}
	fail := b.f.failOn != "" && strings.Contains(user, b.f.failOn)
	if fail {
		info.Status = http.StatusBadRequest
	}
	if b.opts.Observe != nil {
		b.opts.Observe(info)
	}
	if fail {
		return "", errors.New("fake: bad request")
	}
	return fakeAnswer(tag, b.opts.Model), nil
}

// answerFact is the pattern a test case expects; every fake answer has it.
const answerFact = `\banswer\b`

// caseText is a case file whose answer must match the pattern expected.
func caseText(id, question, expected string) string {
	return fmt.Sprintf("---\nid: %s\nfiles: [a.go]\nmax_answer_chars: 200\n"+
		"expected:\n  - '%s'\noracle: the answer\n---\n%s\n", id, expected, question)
}

// testCase parses a case the way loadCases does, so its patterns compile.
func testCase(t *testing.T, id, question string) Case {
	t.Helper()
	return testCaseExpecting(t, id, question, answerFact)
}

func testCaseExpecting(t *testing.T, id, question, expected string) Case {
	t.Helper()
	c, err := parseCase([]byte(caseText(id, question, expected)))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// testBatch is a selection of two cases on two arms at two reps: 8 jobs.
type testBatch struct {
	opts    runOptions
	cases   []Case
	corpora map[string]Corpus
}

func newTestBatch(t *testing.T, fake *fakeLLM) *testBatch {
	t.Helper()
	cases := []Case{
		testCase(t, "alpha", "What does alpha define?"),
		testCase(t, "beta", "What does beta define?"),
	}
	corpora := map[string]Corpus{}
	for _, c := range cases {
		corpora[c.ID] = testCorpus()
	}
	return &testBatch{
		opts: runOptions{
			armIDs: "haiku55,sonnet55", via: "auto", reps: 2, workers: 2,
			maxRounds: evalbatch.DefaultMaxRounds, split: "all",
			outDir: filepath.Join(t.TempDir(), "run"), selectBackend: fake.selectBackend,
		},
		cases:   cases,
		corpora: corpora,
	}
}

func (tb *testBatch) jobCount() int {
	return len(strings.Split(tb.opts.armIDs, ",")) * len(tb.cases) * tb.opts.reps
}

func (tb *testBatch) run(ctx context.Context) error {
	return runBatch(ctx, tb.opts, tb.cases, tb.corpora, progstatus.New("csl-ask-eval-test"))
}

func readResults(t *testing.T, dir string) ([]Row, []ErrRow) {
	t.Helper()
	rows, err := readJSONL[Row](filepath.Join(dir, "results.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	errs, err := readJSONL[ErrRow](filepath.Join(dir, "errors.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return rows, errs
}

// roundStatus returns the status of the run of one job's round in the run
// directory dir, and false when that round has no run.
func roundStatus(t *testing.T, dir, armID, caseID string, rep, round int) (workflow.Status, bool) {
	t.Helper()
	store, err := workflow.NewFileStore(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	id := job{arm: Arm{ID: armID}, c: Case{ID: caseID}, rep: rep}.key().RunID(round)
	in, found, err := workflow.New(store, workflow.Config{}).Find(id)
	if err != nil {
		t.Fatal(err)
	}
	return in.Status, found
}

// rowJSON is a row as one results.jsonl line, so rows compare as written.
func rowJSON(t *testing.T, r Row) string {
	t.Helper()
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRunBatchWritesRows(t *testing.T) {
	fake := newFakeLLM("only")
	tb := newTestBatch(t, fake)
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}

	// The rows the batch must write, built by hand from the fake's answers.
	arms, err := selectArms(tb.opts.armIDs)
	if err != nil {
		t.Fatal(err)
	}
	var want []Row
	for _, arm := range arms {
		for _, c := range tb.cases {
			corpus := tb.corpora[c.ID]
			answer := fakeAnswer("only", arm.Model)
			for rep := 1; rep <= tb.opts.reps; rep++ {
				want = append(want, Row{
					ID: c.ID, Split: c.Split, Variant: arm.ID, Via: "fake", Rep: rep,
					Answer: answer, Grade: grade(c, corpus, answer),
					CorpusFiles: len(corpus.Files), CorpusLines: corpus.Lines(),
					CorpusChars: corpus.Bytes(), Model: arm.Model,
					PromptTokens: fakePromptTokens, CompletionTokens: fakeCompletionTokens,
					CostUSD:   ask.CostUSD(arm.Model, fakePromptTokens, fakeCompletionTokens),
					LatencyMS: fakeLatency.Milliseconds(), Attempts: 1,
					Trace: filepath.Join(tb.opts.outDir, "traces",
						fmt.Sprintf("%s__%s__rep%d.json", arm.ID, c.ID, rep)),
				})
			}
		}
	}
	sortRows(want)

	rows, errs := readResults(t, tb.opts.outDir)
	if len(errs) != 0 {
		t.Fatalf("errors.jsonl has %d rows, want none: %+v", len(errs), errs)
	}
	if len(rows) != len(want) {
		t.Fatalf("results.jsonl has %d rows, want %d", len(rows), len(want))
	}
	for i := range want {
		if got, w := rowJSON(t, rows[i]), rowJSON(t, want[i]); got != w {
			t.Errorf("row %d:\n got %s\nwant %s", i, got, w)
		}
	}
	if n := fake.callCount(); n != len(want) {
		t.Errorf("fake called %d times, want %d", n, len(want))
	}
}

// TestRunBatchRetriesErrors: an error row stays in errors.jsonl, out of
// the scored rows, with the rounds its job has finished, also while a
// rerun's new round is cut short. A rerun asks each job that ended in an
// error row again, as a new round with its own trace, and asks no job that
// has a row.
func TestRunBatchRetriesErrors(t *testing.T) {
	fake := newFakeLLM("first")
	fake.failOn = "What does beta define?"
	tb := newTestBatch(t, fake)
	tb.opts.workers = 1 // one call at a time, so the kill cuts exactly one call short
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	half := tb.jobCount() / 2
	first, firstErrs := readResults(t, tb.opts.outDir)
	if len(first) != half || len(firstErrs) != half {
		t.Fatalf("first run wrote %d rows and %d error rows, want %d of each",
			len(first), len(firstErrs), half)
	}
	checkErrRows := func(when string, errs []ErrRow) {
		t.Helper()
		for _, e := range errs {
			if e.ID != "beta" || e.Class != "http-400" || e.Rounds != 1 {
				t.Errorf("%s: error row %+v, want case beta, class http-400, 1 round", when, e)
			}
		}
	}
	checkErrRows("first run", firstErrs)

	fake.failOn = "" // the provider answers beta now
	runKilledAtNextCall(t, tb, fake)
	rows, errs := readResults(t, tb.opts.outDir)
	if len(rows) != half || len(errs) != half {
		t.Fatalf(
			"killed rerun wrote %d rows and %d error rows, want %d of each",
			len(rows),
			len(errs),
			half,
		)
	}
	checkErrRows("while round 2 runs", errs)

	fake.setTag("second")
	calls := fake.callCount()
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := fake.callCount() - calls; n != half {
		t.Errorf("rerun called the fake %d times, want once per error row: %d", n, half)
	}
	rows, errs = readResults(t, tb.opts.outDir)
	if len(rows) != tb.jobCount() || len(errs) != 0 {
		t.Fatalf("rerun wrote %d rows and %d error rows, want %d and none",
			len(rows), len(errs), tb.jobCount())
	}
	final := map[string]bool{}
	for _, r := range rows {
		final[rowJSON(t, r)] = true
		round2 := strings.HasPrefix(r.Answer, "second:") &&
			strings.HasSuffix(r.Trace, "__round2.json")
		if r.ID == "beta" && !round2 {
			t.Errorf("beta row %s rep%d is not from round 2: answer %q, trace %s",
				r.Variant, r.Rep, r.Answer, r.Trace)
		}
	}
	for _, r := range first {
		if !final[rowJSON(t, r)] {
			t.Errorf(
				"row %s %s rep%d from the first run changed or is gone",
				r.Variant,
				r.ID,
				r.Rep,
			)
		}
	}

	calls = fake.callCount()
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := fake.callCount() - calls; n != 0 {
		t.Errorf("a run with every job done called the fake %d times, want none", n)
	}
}

// runKilledAtNextCall reruns tb with a kill that cuts its first call
// short, and checks the rerun stopped there, naming -out to resume.
func runKilledAtNextCall(t *testing.T, tb *testBatch, fake *fakeLLM) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	base := fake.callCount()
	fake.onCall = func(ctx context.Context, n int) error {
		if n == base+1 {
			cancel()
			return ctx.Err()
		}
		return nil
	}
	defer func() { fake.onCall = nil }()
	err := tb.run(ctx)
	if err == nil || !strings.Contains(err.Error(), "-out "+tb.opts.outDir) {
		t.Fatalf("killed rerun returned %v, want the interrupt naming -out", err)
	}
	if n := fake.callCount() - base; n != 1 {
		t.Fatalf("killed rerun called the fake %d times, want 1", n)
	}
}

func TestRunBatchChecksFlags(t *testing.T) {
	for _, tc := range []struct {
		name      string
		workers   int
		maxRounds int
		refusal   string // in the error of a refused run; "" for a run that goes ahead
	}{
		{"no workers", 0, evalbatch.DefaultMaxRounds, "-workers"},
		{"workers over the cap", 9, evalbatch.DefaultMaxRounds, "-workers"},
		{"workers at the cap", 8, evalbatch.DefaultMaxRounds, ""},
		{"no rounds", 2, 0, "-max-rounds"},
		{"one round", 2, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeLLM("only")
			tb := newTestBatch(t, fake)
			tb.opts.workers, tb.opts.maxRounds = tc.workers, tc.maxRounds
			err := tb.run(context.Background())
			if tc.refusal == "" {
				if err != nil {
					t.Fatal(err)
				}
				if n := fake.callCount(); n != tb.jobCount() {
					t.Errorf("fake called %d times, want %d", n, tb.jobCount())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.refusal) {
				t.Fatalf("run returned %v, want a refusal naming %s", err, tc.refusal)
			}
			if n := fake.callCount(); n != 0 {
				t.Errorf("refused run called the fake %d times", n)
			}
		})
	}
}

func TestRunBatchRefusesChangedBatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, tb *testBatch)
		names  string // in the refusal: what changed
	}{
		{"question edited", func(t *testing.T, tb *testBatch) {
			tb.cases[1] = testCase(t, "beta", "What does beta export?")
		}, "case beta: its question changed"},
		{"corpus file edited", func(_ *testing.T, tb *testBatch) {
			corpus := testCorpus()
			corpus.Files[0].lines[3] = "\treturn errors.New(mode)"
			tb.corpora["beta"] = corpus
		}, "case beta: its corpus file changed: pkg/thing.go"},
		{"search returned other files", func(_ *testing.T, tb *testBatch) {
			corpus := testCorpus()
			corpus.Files = append(corpus.Files, CorpusFile{Path: "pkg/other.go", lines: []string{"package pkg"}})
			tb.corpora["beta"] = corpus
		}, "case beta: its search returned other files: gained pkg/other.go"},
		{"case dropped", func(_ *testing.T, tb *testBatch) { tb.cases = tb.cases[:1] }, "case beta is not selected"},
		{"arm dropped", func(_ *testing.T, tb *testBatch) { tb.opts.armIDs = "haiku55" }, "arm sonnet55 is not selected"},
		{"fewer reps", func(_ *testing.T, tb *testBatch) { tb.opts.reps = 1 }, "-reps is 1, was 2"},
		{"other backend", func(_ *testing.T, tb *testBatch) {
			other := newFakeLLM("only")
			other.name = "other"
			tb.opts.selectBackend = other.selectBackend
		}, "the backend is other, was fake"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeLLM("only")
			tb := newTestBatch(t, fake)
			if err := tb.run(context.Background()); err != nil {
				t.Fatal(err)
			}
			calls := fake.callCount()
			tc.change(t, tb)
			err := tb.run(context.Background())
			if err == nil || !strings.Contains(err.Error(), "pick a new -out") {
				t.Fatalf("resume of a changed batch returned %v, want a refusal", err)
			}
			if !strings.Contains(err.Error(), tc.names) {
				t.Errorf("refusal %q does not say %q", err, tc.names)
			}
			if n := fake.callCount(); n != calls {
				t.Errorf("refused resume called the fake %d times", n-calls)
			}
		})
	}
}

// TestJobID: a job's runs keep the ids a run directory from before
// kit/evalbatch holds, so it still resumes. kit/evalbatch tests the id
// rule itself.
func TestJobID(t *testing.T) {
	j := job{arm: Arm{ID: "haiku55"}, c: Case{ID: "belt-validmode"}, rep: 1}
	const round1 = "haiku55.belt-validmode.r1-ad17c7fbbbeb20ba"
	if got := j.key().RunID(1); got != round1 {
		t.Errorf("round 1 run id = %q, want %q", got, round1)
	}
	const round2 = round1 + ".round2"
	if got := j.key().RunID(2); got != round2 {
		t.Errorf("round 2 run id = %q, want %q", got, round2)
	}
}

// withExpected returns cases with every expected pattern replaced by
// expected, as an edit of the case files would.
func withExpected(t *testing.T, cases []Case, expected string) []Case {
	t.Helper()
	out := make([]Case, len(cases))
	for i, c := range cases {
		out[i] = testCaseExpecting(t, c.ID, c.Question, expected)
	}
	return out
}

// TestRunBatchGradesWithCurrentCases: a pattern edit does not block a
// resume, the resume asks only the jobs it adds, and every row, old or
// new, is graded with the edited pattern.
func TestRunBatchGradesWithCurrentCases(t *testing.T) {
	fake := newFakeLLM("only")
	tb := newTestBatch(t, fake)
	tb.opts.reps = 1
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := fake.callCount()

	const unsaid = `\bnever said\b`
	tb.cases = withExpected(t, tb.cases, unsaid)
	tb.opts.reps = 2
	if err := tb.run(context.Background()); err != nil {
		t.Fatalf("resume after a pattern edit returned %v, want it to go ahead", err)
	}
	if n := fake.callCount() - first; n != tb.jobCount()/2 {
		t.Errorf("resume called the fake %d times, want once per new rep: %d", n, tb.jobCount()/2)
	}
	rows, _ := readResults(t, tb.opts.outDir)
	if len(rows) != tb.jobCount() {
		t.Fatalf("got %d rows, want %d", len(rows), tb.jobCount())
	}
	for _, r := range rows {
		if r.Grade.Pass || r.Grade.Found != 0 || fmt.Sprint(r.Grade.Missing) != "["+unsaid+"]" {
			t.Errorf("row %s %s rep%d graded %+v, want a miss on the edited pattern %s",
				r.Variant, r.ID, r.Rep, r.Grade, unsaid)
		}
	}
}

// diskCorpus writes testCorpus's file under a temp root and reads it back
// as resolveCorpus does, so -regrade can read it again from run.json.
func diskCorpus(t *testing.T) Corpus {
	t.Helper()
	root, f := t.TempDir(), testCorpus().Files[0]
	path := filepath.Join(root, f.Path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(f.lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cf, err := readCorpusFile(root, f.Path)
	if err != nil {
		t.Fatal(err)
	}
	return Corpus{Root: root, Files: []CorpusFile{cf}}
}

// TestRunBatchKeepsRegrade: a resume after -regrade writes the grades the
// regrade gave, not the ones the answers had when they were asked.
func TestRunBatchKeepsRegrade(t *testing.T) {
	fake := newFakeLLM("only")
	tb := newTestBatch(t, fake)
	for id := range tb.corpora {
		tb.corpora[id] = diskCorpus(t)
	}
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}

	const unsaid = `\bnever said\b`
	casesDir := t.TempDir()
	for _, c := range tb.cases {
		text := caseText(c.ID, c.Question, unsaid)
		if err := os.WriteFile(filepath.Join(casesDir, c.ID+".md"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := regrade(tb.opts.outDir, casesDir); err != nil {
		t.Fatal(err)
	}
	regraded, _ := readResults(t, tb.opts.outDir)
	for _, r := range regraded {
		if r.Grade.Pass {
			t.Fatalf("regrade left row %s %s rep%d passing, want the edited pattern to fail it",
				r.Variant, r.ID, r.Rep)
		}
	}

	calls := fake.callCount()
	tb.cases = withExpected(t, tb.cases, unsaid)
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := fake.callCount() - calls; n != 0 {
		t.Errorf("resume of a finished run called the fake %d times, want none", n)
	}
	rows, _ := readResults(t, tb.opts.outDir)
	if len(rows) != len(regraded) {
		t.Fatalf("resume wrote %d rows, the regrade %d", len(rows), len(regraded))
	}
	for i := range rows {
		if got, want := rowJSON(t, rows[i]), rowJSON(t, regraded[i]); got != want {
			t.Errorf("row %d after the resume:\n got %s\nwant %s", i, got, want)
		}
	}
}

// TestRunBatchSavesFinishedCallAtCancel: a call that got a response, here
// a 400, is saved as an error row though the context ends as it returns,
// so the resume does not ask that round again.
func TestRunBatchSavesFinishedCallAtCancel(t *testing.T) {
	fake := newFakeLLM("only")
	fake.failOn = "What does beta define?"
	tb := newTestBatch(t, fake)
	tb.cases, tb.opts.armIDs, tb.opts.reps = tb.cases[1:], "haiku55", 1
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake.onCall = func(context.Context, int) error {
		cancel() // the stop lands while the call is under way; it still gets its 400
		return nil
	}
	_ = tb.run(ctx) // the stop may or may not be reported; the state below is the contract
	if s, found := roundStatus(t, tb.opts.outDir, "haiku55", "beta", 1, 1); !found ||
		s != workflow.StatusCompleted {
		t.Fatalf("round 1 is %q (found %v), want completed with its error row", s, found)
	}

	fake.onCall = nil
	tb.opts.maxRounds = 1 // a rerun may not start round 2, so any call re-asks round 1
	calls := fake.callCount()
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := fake.callCount() - calls; n != 0 {
		t.Errorf("resume called the fake %d times, want none: round 1 was paid for", n)
	}
	_, errs := readResults(t, tb.opts.outDir)
	if len(errs) != 1 || errs[0].Class != "http-400" || errs[0].Rounds != 1 {
		t.Errorf("errors.jsonl = %+v, want round 1's http-400 row", errs)
	}
}

func TestCutShort(t *testing.T) {
	live := context.Background()
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	status := func(code int) []llm.CallInfo { return []llm.CallInfo{{Status: code}} }
	fail := errors.New("fake: failed")
	for _, tc := range []struct {
		name  string
		ctx   context.Context
		err   error
		calls []llm.CallInfo
		want  bool
	}{
		{"answered", ended, nil, status(http.StatusOK), false},
		{"failed with ctx alive", live, fail, nil, false},
		{"call cancelled", ended, fmt.Errorf("llm: call: %w", context.Canceled), nil, true},
		{"cancelled during a retry after a 429", ended, context.Canceled, status(429), true},
		{"no response", ended, fail, nil, true},
		{"CLI killed", ended, fail, status(1), true},
		{"a 400 as ctx ended", ended, fail, status(http.StatusBadRequest), false},
		{"a 500 as ctx ended", ended, fail, status(http.StatusInternalServerError), false},
	} {
		if got := cutShort(tc.ctx, tc.err, tc.calls); got != tc.want {
			t.Errorf("%s: cutShort = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRunBatchRefusesDuplicateArm(t *testing.T) {
	for _, ids := range []string{"haiku55,haiku55", "haiku55, sonnet55,haiku55"} {
		if _, err := selectArms(ids); err == nil ||
			!strings.Contains(err.Error(), `"haiku55" is in -arms twice`) {
			t.Errorf("selectArms(%q) returned %v, want a refusal naming haiku55", ids, err)
		}
	}
	fake := newFakeLLM("only")
	tb := newTestBatch(t, fake)
	tb.opts.armIDs = "haiku55,haiku55"
	if err := tb.run(context.Background()); err == nil {
		t.Fatal("a batch with one arm twice ran, want a refusal")
	}
	if n := fake.callCount(); n != 0 {
		t.Errorf("refused batch called the fake %d times", n)
	}
}
