package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/mad01/thismoon/tools/humanizer/internal/judge"
)

// The fake backend's verdict and usage block, the same on every exchange.
const (
	fakeVerdict          = "likely_ai"
	fakeConfidence       = 70
	fakePromptTokens     = 1000
	fakeCompletionTokens = 50
	fakeLatency          = 25 * time.Millisecond
)

// fakeLLM stands in for the judge's backend: it answers at once with a
// verdict, counts the exchanges, and never touches the network.
type fakeLLM struct {
	name    string // the backend name a run records
	failOn  string // an exchange whose passage holds this gets status 400
	breakAt int    // the exchange with this number replies with no JSON
	// onCall runs as the n-th exchange starts. An error it returns is the
	// exchange's, as if it died before it had a response.
	onCall func(ctx context.Context, n int) error

	mu    sync.Mutex
	tag   string // the summary of every verdict, so a test can tell which run asked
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

func fakeReply(tag string) string {
	return fmt.Sprintf(`{"verdict": %q, "signals": [{"pattern": "uniform cadence", `+
		`"severity": "warning", "excerpt": "the passage"}], "confidence_basis": "50 + 20", `+
		`"confidence": %d, "summary": %q}`, fakeVerdict, fakeConfidence, tag)
}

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
	if n == b.f.breakAt {
		return "not a verdict", nil
	}
	return fakeReply(tag), nil
}

func testCase(id, label, bucket string) Case {
	return Case{
		ID: id, Label: label, Bucket: bucket, Split: "train",
		Text: "The passage of case " + id + " runs on long enough to give the judge " +
			"something to read: well over twenty words, in plain sentences.",
	}
}

// testBatch is a selection of two cases on two arms at two reps: 8 jobs.
type testBatch struct {
	opts  runOptions
	cases []Case
}

func newTestBatch(t *testing.T, fake *fakeLLM) *testBatch {
	t.Helper()
	return &testBatch{
		opts: runOptions{
			armIDs: "haiku55,haiku45", reps: 2, workers: 2,
			maxRounds: evalbatch.DefaultMaxRounds, split: "all",
			outDir: filepath.Join(t.TempDir(), "run"), selectBackend: fake.selectBackend,
		},
		cases: []Case{
			testCase("ai-alpha", "likely_ai", "ai"),
			testCase("human-beta", "likely_human", "human"),
		},
	}
}

func (tb *testBatch) jobCount() int {
	return len(strings.Split(tb.opts.armIDs, ",")) * len(tb.cases) * tb.opts.reps
}

func (tb *testBatch) run(ctx context.Context) error {
	return runBatch(ctx, tb.opts, tb.cases, progstatus.NewWriter(io.Discard, "judge-eval-test"))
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

// rowSet is rows as results.jsonl lines, for a check that rows survive.
func rowSet(t *testing.T, rows []Row) map[string]bool {
	t.Helper()
	set := map[string]bool{}
	for _, r := range rows {
		set[rowJSON(t, r)] = true
	}
	return set
}

func checkKept(t *testing.T, before, after []Row) {
	t.Helper()
	now := rowSet(t, after)
	for _, r := range before {
		if !now[rowJSON(t, r)] {
			t.Errorf(
				"row %s %s rep%d from an earlier run changed or is gone",
				r.Variant,
				r.ID,
				r.Rep,
			)
		}
	}
}

// TestRunBatchWritesRows pins the run directory a full batch writes: one
// row per job in arm, case, rep order, no error rows, a trace per row, and
// run.json and summary.md in their shape from before resumable runs.
func TestRunBatchWritesRows(t *testing.T) {
	fake := newFakeLLM("only")
	tb := newTestBatch(t, fake)
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	dir := tb.opts.outDir

	arms, err := selectArms(tb.opts.armIDs)
	if err != nil {
		t.Fatal(err)
	}
	var want []Row
	for _, arm := range arms {
		for _, c := range tb.cases {
			for rep := range tb.opts.reps {
				want = append(want, Row{
					ID: c.ID, Bucket: c.Bucket, Split: c.Split, Label: c.Label,
					Variant: arm.ID, Rep: rep, Verdict: fakeVerdict,
					Confidence: float64(fakeConfidence) / 100, Signals: 1, Summary: "only",
					Grade: grade(c, fakeVerdict), Model: arm.Model,
					PromptTokens: fakePromptTokens, CompletionTokens: fakeCompletionTokens,
					CostUSD:   costUSD(arm.Model, fakePromptTokens, fakeCompletionTokens),
					LatencyMS: fakeLatency.Milliseconds(), Attempts: 1,
					Trace: filepath.Join(dir, "traces",
						fmt.Sprintf("%s__%s__rep%d.json", arm.ID, c.ID, rep)),
				})
			}
		}
	}
	sortRows(want)

	rows, errs := readResults(t, dir)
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
		if _, err := os.Stat(want[i].Trace); err != nil {
			t.Errorf("trace of row %d: %v", i, err)
		}
	}
	if n := fake.callCount(); n != len(want) {
		t.Errorf("fake called %d times, want %d", n, len(want))
	}

	meta := readMeta(t, dir)
	sum := sha256.Sum256([]byte(judge.SystemPrompt))
	if meta.RunID != meta.StartedAt.Format(runIDLayout) || meta.Reps != 2 ||
		len(meta.Arms) != 2 || strings.Join(meta.Cases, ",") != "ai-alpha,human-beta" ||
		meta.SystemPromptSHA != hex.EncodeToString(sum[:]) || !meta.JudgeContractRetry ||
		meta.Resumed != nil {
		t.Errorf("run.json = %+v", meta)
	}
	summary, err := os.ReadFile(filepath.Join(dir, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(summary), "# Judge eval: "+meta.RunID+"\n") ||
		!strings.Contains(string(summary), "2 reps, 2 arms, 8 rows, 0 errors.") {
		t.Errorf("summary.md starts %q", string(summary[:min(len(summary), 300)]))
	}
}

// TestRunBatchResumesAfterKill: a kill loses only the call in flight. The
// files of the killed run hold the rows of the jobs that finished, the cut
// call is no error row, and the rerun asks only the jobs left, the cut one
// as the same round.
func TestRunBatchResumesAfterKill(t *testing.T) {
	for _, tc := range []struct {
		name    string
		breakAt int // the exchange that breaks the JSON contract, 0 for none
		killAt  int // the exchange the kill cuts short
	}{
		// Exchanges 1 and 2 finish two jobs; the third job's call dies
		// before any response.
		{"between calls", 0, 3},
		// The third job's first exchange gets a reply that breaks the
		// contract, and the kill cuts its retry short: a call with a
		// response that is still cut short.
		{"mid call", 3, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const done = 2
			fake := newFakeLLM("first")
			fake.breakAt = tc.breakAt
			tb := newTestBatch(t, fake)
			tb.opts.workers = 1 // one call at a time, so the kill cuts exactly one call short
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fake.onCall = func(ctx context.Context, n int) error {
				if n == tc.killAt {
					cancel()
					return ctx.Err()
				}
				return nil
			}
			err := tb.run(ctx)
			want := fmt.Sprintf("interrupted with %d of %d jobs done", done, tb.jobCount())
			if !errors.Is(err, errInterrupted) || !strings.Contains(err.Error(), want) ||
				!strings.Contains(err.Error(), "-out "+tb.opts.outDir) {
				t.Fatalf("killed run returned %v, want %q naming -out", err, want)
			}
			first, errs := readResults(t, tb.opts.outDir)
			if len(first) != done || len(errs) != 0 {
				t.Fatalf("killed run wrote %d rows and %d error rows, want %d and none",
					len(first), len(errs), done)
			}

			fake.onCall, fake.breakAt = nil, 0
			fake.setTag("second")
			calls := fake.callCount()
			if err := tb.run(context.Background()); err != nil {
				t.Fatal(err)
			}
			if n := fake.callCount() - calls; n != tb.jobCount()-done {
				t.Errorf("rerun called the fake %d times, want once per job left: %d",
					n, tb.jobCount()-done)
			}
			rows, errs := readResults(t, tb.opts.outDir)
			if len(rows) != tb.jobCount() || len(errs) != 0 {
				t.Fatalf("rerun wrote %d rows and %d error rows, want %d and none",
					len(rows), len(errs), tb.jobCount())
			}
			checkKept(t, first, rows)
			for _, r := range rows {
				if r.Attempts != 1 || strings.Contains(r.Trace, "__round") {
					t.Errorf("row %s %s rep%d: %d attempts, trace %s; want round 1 asked once",
						r.Variant, r.ID, r.Rep, r.Attempts, r.Trace)
				}
			}
		})
	}
}

// TestRunBatchRetriesErrorsUpToCap: an error row stays in errors.jsonl,
// out of the scored rows. Each rerun gives its job one new round, with its
// own trace, until the job has had -max-rounds; then no rerun asks it.
func TestRunBatchRetriesErrorsUpToCap(t *testing.T) {
	fake := newFakeLLM("only")
	fake.failOn = "human-beta" // the provider refuses every beta passage
	tb := newTestBatch(t, fake)
	half := tb.jobCount() / 2
	for i, step := range []struct {
		maxRounds int
		calls     int // the calls the run makes
		rounds    int // the rounds each beta job has finished after it
	}{
		{evalbatch.DefaultMaxRounds, tb.jobCount(), 1},
		{1, 0, 1}, // -max-rounds 1 gives no job a second round
		{evalbatch.DefaultMaxRounds, half, 2},
		{evalbatch.DefaultMaxRounds, half, 3},
		{evalbatch.DefaultMaxRounds, 0, 3}, // at the cap: never asked again
	} {
		tb.opts.maxRounds = step.maxRounds
		calls := fake.callCount()
		if err := tb.run(context.Background()); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
		if n := fake.callCount() - calls; n != step.calls {
			t.Errorf("run %d called the fake %d times, want %d", i+1, n, step.calls)
		}
		rows, errs := readResults(t, tb.opts.outDir)
		if len(rows) != half || len(errs) != half {
			t.Fatalf("run %d wrote %d rows and %d error rows, want %d of each",
				i+1, len(rows), len(errs), half)
		}
		for _, e := range errs {
			trace := fmt.Sprintf("__rep%d.json", e.Rep)
			if step.rounds > 1 {
				trace = fmt.Sprintf("__rep%d__round%d.json", e.Rep, step.rounds)
			}
			if e.ID != "human-beta" || e.Class != "http-400" || e.Rounds != step.rounds ||
				!strings.HasSuffix(e.Trace, trace) {
				t.Errorf("run %d: error row %+v, want beta, http-400, %d rounds, trace *%s",
					i+1, e, step.rounds, trace)
			}
		}
	}
}

// TestRunBatchRetryReplacesErrorRow: a job whose new round answers gets
// its row from that round, and the rows of the first run stay as they were.
func TestRunBatchRetryReplacesErrorRow(t *testing.T) {
	fake := newFakeLLM("first")
	fake.failOn = "human-beta"
	tb := newTestBatch(t, fake)
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	first, _ := readResults(t, tb.opts.outDir)

	fake.failOn = "" // the provider answers beta now
	fake.setTag("second")
	calls := fake.callCount()
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := fake.callCount() - calls; n != tb.jobCount()/2 {
		t.Errorf("rerun called the fake %d times, want once per error row: %d", n, tb.jobCount()/2)
	}
	rows, errs := readResults(t, tb.opts.outDir)
	if len(rows) != tb.jobCount() || len(errs) != 0 {
		t.Fatalf("rerun wrote %d rows and %d error rows, want %d and none",
			len(rows), len(errs), tb.jobCount())
	}
	checkKept(t, first, rows)
	for _, r := range rows {
		round2 := r.Summary == "second" && strings.HasSuffix(r.Trace, "__round2.json")
		if r.ID == "human-beta" && !round2 {
			t.Errorf("beta row %s rep%d is not from round 2: summary %q, trace %s",
				r.Variant, r.Rep, r.Summary, r.Trace)
		}
	}
}

// editBatchJSON rewrites the run directory's batch.json through edit, as
// a run under another prompt or arm definition would have left it.
func editBatchJSON(t *testing.T, dir string, edit func(map[string]any)) {
	t.Helper()
	path := filepath.Join(dir, "batch.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	edit(fields)
	if data, err = json.Marshal(fields); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRunBatchRefusesChangedBatch(t *testing.T) {
	const savedArm = "anthropic/claude-haiku-5.5 (temperature 0, effort default)"
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, tb *testBatch)
		names  string // in the refusal: what changed
	}{
		{"judge prompt", func(t *testing.T, tb *testBatch) {
			editBatchJSON(t, tb.opts.outDir, func(f map[string]any) { f["prompt"] = "0123456789abcdef" })
		}, "the judge prompt is " + shortHash(judge.SystemPrompt) + ", was 0123456789abcdef"},
		{"case text edited", func(_ *testing.T, tb *testBatch) {
			tb.cases[1].Text += " One sentence more."
		}, "case human-beta: its text changed"},
		{"arm setting", func(t *testing.T, tb *testBatch) {
			editBatchJSON(t, tb.opts.outDir, func(f map[string]any) {
				f["arms"].(map[string]any)["haiku55"] = savedArm
			})
		}, "arm haiku55: it is anthropic/claude-haiku-5.5 (temperature default, effort default), " +
			"was " + savedArm},
		{
			"case dropped", func(_ *testing.T, tb *testBatch) { tb.cases = tb.cases[:1] },
			"case human-beta is not selected",
		},
		{
			"arm dropped", func(_ *testing.T, tb *testBatch) { tb.opts.armIDs = "haiku55" },
			"arm haiku45 is not selected",
		},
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

// TestRunBatchResumesAddedJobs: more reps and a new arm resume the run and
// ask only the jobs they add.
func TestRunBatchResumesAddedJobs(t *testing.T) {
	fake := newFakeLLM("first")
	tb := newTestBatch(t, fake)
	tb.opts.armIDs, tb.opts.reps = "haiku55", 1
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	first, _ := readResults(t, tb.opts.outDir)
	for _, step := range []struct {
		name  string
		grow  func()
		calls int
	}{
		{"more reps", func() { tb.opts.reps = 2 }, 2},
		{"a new arm", func() { tb.opts.armIDs = "haiku55,haiku45" }, 4},
	} {
		step.grow()
		calls := fake.callCount()
		if err := tb.run(context.Background()); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if n := fake.callCount() - calls; n != step.calls {
			t.Errorf("%s: resume called the fake %d times, want %d", step.name, n, step.calls)
		}
		rows, errs := readResults(t, tb.opts.outDir)
		if len(rows) != tb.jobCount() || len(errs) != 0 {
			t.Errorf("%s: %d rows and %d error rows, want %d and none",
				step.name, len(rows), len(errs), tb.jobCount())
		}
		checkKept(t, first, rows)
	}
}

// TestRunBatchLocksDirectory: a second run on a directory another run
// holds fails at once and calls nothing.
func TestRunBatchLocksDirectory(t *testing.T) {
	fake := newFakeLLM("only")
	tb := newTestBatch(t, fake)
	second := make(chan error, 1)
	fake.onCall = func(_ context.Context, n int) error {
		if n == 1 {
			second <- tb.run(context.Background())
		}
		return nil
	}
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err == nil || !strings.Contains(err.Error(), "another run holds") {
		t.Errorf("second run returned %v, want a refusal naming the lock", err)
	}
	if n := fake.callCount(); n != tb.jobCount() {
		t.Errorf("fake called %d times, want %d: the first run's calls only", n, tb.jobCount())
	}
}

// TestRunBatchKeepsFinishedCallAtStop: a call that got a response is saved
// though the stop lands as it returns, so the resume does not ask that
// round again.
func TestRunBatchKeepsFinishedCallAtStop(t *testing.T) {
	for _, tc := range []struct {
		name   string
		failOn string
		rows   int
	}{
		{"a verdict", "", 1},
		{"a 400", "human-beta", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeLLM("only")
			fake.failOn = tc.failOn
			tb := newTestBatch(t, fake)
			tb.cases, tb.opts.armIDs, tb.opts.reps = tb.cases[1:], "haiku55", 1
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fake.onCall = func(context.Context, int) error {
				cancel() // the stop lands while the call is under way; it still gets its response
				return nil
			}
			_ = tb.run(ctx) // the stop may or may not be reported; the state below is the contract
			if s, found := roundStatus(t, tb.opts.outDir, "haiku55", "human-beta", 0, 1); !found ||
				s != workflow.StatusCompleted {
				t.Fatalf(
					"round 1 is %q (found %v), want completed with what the call got",
					s,
					found,
				)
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
			rows, errs := readResults(t, tb.opts.outDir)
			if len(rows) != tc.rows || len(rows)+len(errs) != 1 {
				t.Fatalf(
					"%d rows and %d error rows, want %d rows of 1 job",
					len(rows),
					len(errs),
					tc.rows,
				)
			}
			if len(errs) == 1 && (errs[0].Class != "http-400" || errs[0].Rounds != 1) {
				t.Errorf("errors.jsonl = %+v, want round 1's http-400 row", errs)
			}
		})
	}
}

// TestRunBatchTurnsPanicIntoErrorRow: a run that failed, here from a panic
// in the backend, is an error row of class "workflow", and the rerun asks
// its job again as round 2.
func TestRunBatchTurnsPanicIntoErrorRow(t *testing.T) {
	fake := newFakeLLM("first")
	tb := newTestBatch(t, fake)
	tb.opts.workers = 1
	fake.onCall = func(_ context.Context, n int) error {
		if n == 1 {
			panic("fake: provider client broke")
		}
		return nil
	}
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, errs := readResults(t, tb.opts.outDir)
	if len(errs) != 1 || errs[0].Class != "workflow" || errs[0].Rounds != 1 ||
		!strings.Contains(errs[0].Error, "fake: provider client broke") {
		t.Fatalf("errors.jsonl = %+v, want one workflow row naming the panic", errs)
	}
	broke := errs[0]

	fake.onCall = nil
	fake.setTag("second")
	calls := fake.callCount()
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := fake.callCount() - calls; n != 1 {
		t.Errorf("rerun called the fake %d times, want 1", n)
	}
	rows, errs := readResults(t, tb.opts.outDir)
	if len(rows) != tb.jobCount() || len(errs) != 0 {
		t.Fatalf("rerun wrote %d rows and %d error rows, want %d and none",
			len(rows), len(errs), tb.jobCount())
	}
	for _, r := range rows {
		if r.ID == broke.ID && r.Variant == broke.Variant && r.Rep == broke.Rep &&
			(r.Summary != "second" || !strings.HasSuffix(r.Trace, "__round2.json")) {
			t.Errorf("row of the job that broke is not from round 2: %+v", r)
		}
	}
}

func TestRunBatchChecksFlags(t *testing.T) {
	for _, tc := range []struct {
		name      string
		reps      int
		workers   int
		maxRounds int
		refusal   string // in the error of a refused run; "" for a run that goes ahead
	}{
		{"no workers", 2, 0, evalbatch.DefaultMaxRounds, "-workers"},
		{"workers over the cap", 2, 9, evalbatch.DefaultMaxRounds, "-workers"},
		{"workers at the cap", 2, 8, evalbatch.DefaultMaxRounds, ""},
		{"no rounds", 2, 2, 0, "-max-rounds"},
		{"one round", 2, 2, 1, ""},
		{"no reps", 0, 2, evalbatch.DefaultMaxRounds, "-reps"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeLLM("only")
			tb := newTestBatch(t, fake)
			tb.opts.reps, tb.opts.workers, tb.opts.maxRounds = tc.reps, tc.workers, tc.maxRounds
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

func TestRunBatchRefusesDuplicateArm(t *testing.T) {
	for _, ids := range []string{"haiku55,haiku55", "haiku55, haiku45,haiku55"} {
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

// TestRunBatchKeepsFirstStart: run.json reports when the first invocation
// started, under the same run id, and when the latest resumed it.
func TestRunBatchKeepsFirstStart(t *testing.T) {
	fake := newFakeLLM("only")
	tb := newTestBatch(t, fake)
	tb.opts.reps = 1
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := readMeta(t, tb.opts.outDir)

	tb.opts.reps = 2
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	second := readMeta(t, tb.opts.outDir)
	if !second.StartedAt.Equal(first.StartedAt) || second.RunID != first.RunID {
		t.Errorf("resumed run.json started %v as %s, want the first start %v as %s",
			second.StartedAt, second.RunID, first.StartedAt, first.RunID)
	}
	if second.Resumed == nil || !second.Resumed.After(first.Finished) {
		t.Errorf("resumed run.json has resumed %v, want a time after the first run finished %v",
			second.Resumed, first.Finished)
	}
	if second.Reps != 2 {
		t.Errorf("resumed run.json has %d reps, want 2", second.Reps)
	}
}

// TestReportRendersBatchDir: -report re-renders a run directory that also
// holds the batch's state/, batch.json and batch.lock, to the summary the
// run wrote.
func TestReportRendersBatchDir(t *testing.T) {
	fake := newFakeLLM("only")
	tb := newTestBatch(t, fake)
	if err := tb.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	dir := tb.opts.outDir
	for _, name := range []string{"state", "batch.json", "batch.lock"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("run directory lacks %s: %v", name, err)
		}
	}
	written, err := os.ReadFile(filepath.Join(dir, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	if err := rerender(dir, tb.cases); err != nil {
		t.Fatal(err)
	}
	rendered, err := os.ReadFile(filepath.Join(dir, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(rendered) != string(written) {
		t.Errorf("-report wrote another summary:\n%s\nthe run wrote:\n%s", rendered, written)
	}
}

// TestJobID: a job's runs are named by its arm, case and rep, which is
// how a rerun finds them. kit/evalbatch tests the id rule itself.
func TestJobID(t *testing.T) {
	j := job{arm: Arm{ID: "haiku55"}, c: Case{ID: "ai-slop-readme"}, rep: 0}
	const round1 = "haiku55.ai-slop-readme.r0-d65318f570f46c35"
	if got := j.key().RunID(1); got != round1 {
		t.Errorf("round 1 id = %s, want %s", got, round1)
	}
	if got := j.key().RunID(2); got != round1+".round2" {
		t.Errorf("round 2 id = %s, want %s.round2", got, round1)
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
		{"call cancelled", ended, fmt.Errorf("judge: %w", context.Canceled), nil, true},
		{
			"contract retry cancelled", ended, fmt.Errorf("judge: retry: %w", context.Canceled),
			status(http.StatusOK), true,
		},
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
