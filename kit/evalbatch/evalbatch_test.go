package evalbatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/evalbatch"
	"github.com/mad01/thismoon/kit/workflow"
)

// saved is what a fake call saves: an answer, or the error of an error row.
type saved struct {
	Answer string `json:"answer,omitempty"`
	Error  string `json:"error,omitempty"`
}

func isErrorRow(raw json.RawMessage) (bool, error) {
	var s saved
	if err := json.Unmarshal(raw, &s); err != nil {
		return false, err
	}
	return s.Error != "", nil
}

// fake stands in for an eval's paid call: it answers at once, counts the
// calls, and never touches the network.
type fake struct {
	jobs []evalbatch.Job
	// onCall runs as the n-th call starts. An error it returns is the
	// call's, as if the call died before it had a response.
	onCall func(ctx context.Context, n int) error

	mu      sync.Mutex
	tag     string          // starts every answer, so a test can tell which run asked
	failing map[string]bool // cases whose calls give an error row
	calls   int
}

func (f *fake) call(ctx context.Context, job, round int) (any, error) {
	f.mu.Lock()
	f.calls++
	n, tag, fail := f.calls, f.tag, f.failing[f.jobs[job].Parts[1]]
	f.mu.Unlock()
	if f.onCall != nil {
		if err := f.onCall(ctx, n); err != nil {
			return nil, err
		}
	}
	if fail {
		return saved{Error: fmt.Sprintf("bad request in round %d", round)}, nil
	}
	return saved{Answer: fmt.Sprintf("%s: round %d", tag, round)}, nil
}

func (f *fake) set(tag string, failing ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tag, f.failing = tag, map[string]bool{}
	for _, c := range failing {
		f.failing[c] = true
	}
}

func (f *fake) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// fingerprint is a test batch's batch.json: a prompt, and a text hash per
// case.
type fingerprint struct {
	Prompt string            `json:"prompt"`
	Cases  map[string]string `json:"cases"`
}

// testBatch is two models by two cases by two reps: 8 jobs, the cases
// alpha and beta.
type testBatch struct {
	dir       string
	workers   int
	maxRounds int
	started   time.Time
	cases     []string
	fp        fingerprint
	fake      *fake
}

func newTestBatch(t *testing.T) *testBatch {
	t.Helper()
	return &testBatch{
		dir: filepath.Join(t.TempDir(), "run"), workers: 2, maxRounds: evalbatch.DefaultMaxRounds,
		cases: []string{"alpha", "beta"},
		fp:    fingerprint{Prompt: "p1", Cases: map[string]string{"alpha": "a1", "beta": "b1"}},
		fake:  &fake{tag: "first"},
	}
}

func (tb *testBatch) jobs() []evalbatch.Job {
	var jobs []evalbatch.Job
	for _, model := range []string{"m1", "m2"} {
		for _, c := range tb.cases {
			for rep := 1; rep <= 2; rep++ {
				jobs = append(jobs, evalbatch.Job{Parts: []string{model, c}, Rep: rep})
			}
		}
	}
	return jobs
}

func (tb *testBatch) config() evalbatch.Config {
	fp := tb.fp
	tb.fake.jobs = tb.jobs()
	return evalbatch.Config{
		Dir: tb.dir, DirFlag: "-out", Started: tb.started, Workers: tb.workers,
		MaxRounds: tb.maxRounds, Jobs: tb.fake.jobs, Fingerprint: fp,
		Resumable: func(raw json.RawMessage) ([]string, error) {
			var was fingerprint
			if err := json.Unmarshal(raw, &was); err != nil {
				return nil, err
			}
			var diffs []string
			if was.Prompt != fp.Prompt {
				diffs = append(diffs, "the prompt changed")
			}
			return append(
				diffs,
				evalbatch.ChangedIDs("case", was.Cases, fp.Cases, func(was, is string) string {
					if was == is {
						return ""
					}
					return "its text changed"
				})...), nil
		},
		Call: tb.fake.call, ErrorRow: isErrorRow,
	}
}

// invocation is what one run of the batch saw.
type invocation struct {
	results []evalbatch.Result
	counts  evalbatch.Counts
	resumed bool
	started time.Time
}

// run is one invocation: Open, Drive, Collect and Close.
func (tb *testBatch) run(ctx context.Context) (invocation, error) {
	b, err := evalbatch.Open(tb.config())
	if err != nil {
		return invocation{}, err
	}
	inv := invocation{counts: b.Counts(), resumed: b.Resumed(), started: b.Started()}
	driveErr := b.Drive(ctx)
	results, err := b.Collect()
	inv.results = results
	return inv, errors.Join(driveErr, err, b.Close())
}

func (tb *testBatch) mustRun(t *testing.T) invocation {
	t.Helper()
	inv, err := tb.run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

// roundStatus returns the status of the run of round of job, and false
// when that round has no run.
func (tb *testBatch) roundStatus(
	t *testing.T,
	job evalbatch.Job,
	round int,
) (workflow.Status, bool) {
	t.Helper()
	store, err := workflow.NewFileStore(filepath.Join(tb.dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	in, found, err := workflow.New(store, workflow.Config{}).Find(job.RunID(round))
	if err != nil {
		t.Fatal(err)
	}
	return in.Status, found
}

func decode(t *testing.T, r evalbatch.Result) saved {
	t.Helper()
	var s saved
	if err := json.Unmarshal(r.Output, &s); err != nil {
		t.Fatalf("result %+v: %v", r, err)
	}
	return s
}

// tally counts the results that have finished with a result, with an error
// row or fault, and that are pending.
func tally(t *testing.T, results []evalbatch.Result) (done, errRows, pending int) {
	t.Helper()
	for _, r := range results {
		switch {
		case r.Pending:
			pending++
		case r.Fault != "" || decode(t, r).Error != "":
			errRows++
		default:
			done++
		}
	}
	return done, errRows, pending
}

func TestBatchAsksEveryJobOnce(t *testing.T) {
	tb := newTestBatch(t)
	first := tb.mustRun(t)
	if first.resumed {
		t.Error("a new directory resumed")
	}
	if n := tb.fake.callCount(); n != len(tb.jobs()) {
		t.Errorf("called %d times, want %d", n, len(tb.jobs()))
	}
	for i, r := range first.results {
		if r.Round != 1 || r.Pending || r.Fault != "" || decode(t, r).Answer != "first: round 1" {
			t.Errorf("job %d: %+v, want round 1's answer", i, r)
		}
	}

	second := tb.mustRun(t)
	if n := tb.fake.callCount(); n != len(tb.jobs()) {
		t.Errorf("a rerun of a finished batch made %d calls", n-len(tb.jobs()))
	}
	if !second.resumed || second.counts.Done != len(tb.jobs()) {
		t.Errorf(
			"rerun: resumed %v, counts %+v, want every job done",
			second.resumed,
			second.counts,
		)
	}
	if fmt.Sprint(second.results) != fmt.Sprint(first.results) {
		t.Errorf("rerun results changed:\n got %v\nwant %v", second.results, first.results)
	}
}

func TestBatchResumesAfterKill(t *testing.T) {
	const finishedFirst = 3
	for _, tc := range []struct {
		name string
		// kill cancels the run at the n-th call and returns that call's error.
		kill func(cancel context.CancelFunc) func(ctx context.Context, n int) error
		// cut is the number of calls the kill cut short: each was paid, is
		// not saved, and is asked again on resume.
		cut int
	}{
		{"between calls", func(cancel context.CancelFunc) func(context.Context, int) error {
			return func(_ context.Context, n int) error {
				if n == finishedFirst {
					cancel() // the K-th call is under way and still answers
				}
				return nil
			}
		}, 0},
		{"mid-call", func(cancel context.CancelFunc) func(context.Context, int) error {
			return func(ctx context.Context, n int) error {
				if n == finishedFirst+1 {
					cancel()
					return ctx.Err() // the kill cuts the next call short
				}
				return nil
			}
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tb := newTestBatch(t)
			tb.workers = 1 // one call at a time, so the kill lands after exactly K
			total := len(tb.jobs())

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tb.fake.onCall = tc.kill(cancel)
			killed, err := tb.run(ctx)
			if err != nil {
				t.Fatalf("killed run returned %v, want nil: a stop is not an error", err)
			}
			done, errRows, pending := tally(t, killed.results)
			if done != finishedFirst || errRows != 0 || pending != total-finishedFirst {
				t.Fatalf("killed run: %d done, %d error rows, %d pending, want %d, 0, %d",
					done, errRows, pending, finishedFirst, total-finishedFirst)
			}
			if n := tb.fake.callCount(); n != finishedFirst+tc.cut {
				t.Fatalf("killed run made %d calls, want %d", n, finishedFirst+tc.cut)
			}

			tb.fake.onCall = nil
			tb.fake.set("second")
			resumed := tb.mustRun(t)
			if resumed.counts.Done != finishedFirst || resumed.counts.ToAsk != total-finishedFirst {
				t.Errorf(
					"resume counts %+v, want %d done and the rest left to ask",
					resumed.counts,
					finishedFirst,
				)
			}
			if n := tb.fake.callCount(); n != total+tc.cut {
				t.Errorf(
					"made %d calls over both runs, want once per finished job: %d",
					n,
					total+tc.cut,
				)
			}
			if done, _, _ := tally(t, resumed.results); done != total {
				t.Fatalf("resumed run has %d results, want %d", done, total)
			}
			for i, r := range killed.results {
				if !r.Pending && string(resumed.results[i].Output) != string(r.Output) {
					t.Errorf(
						"job %d from the killed run changed: %s, was %s",
						i,
						resumed.results[i].Output,
						r.Output,
					)
				}
			}
		})
	}
}

// TestBatchKeepsErrorRows: a job that always ends in an error row is asked
// once per run until it has had MaxRounds, then never again, and keeps its
// last error row.
func TestBatchKeepsErrorRows(t *testing.T) {
	for _, maxRounds := range []int{1, evalbatch.DefaultMaxRounds} {
		t.Run(fmt.Sprintf("max rounds %d", maxRounds), func(t *testing.T) {
			tb := newTestBatch(t)
			tb.maxRounds = maxRounds
			tb.fake.set("only", "beta")
			half := len(tb.jobs()) / 2
			for inv := 1; inv <= maxRounds+1; inv++ {
				calls := tb.fake.callCount()
				got := tb.mustRun(t)
				want := 0 // a job at the cap is not asked again
				switch {
				case inv == 1:
					want = len(tb.jobs())
				case inv <= maxRounds:
					want = half // only the jobs that ended in an error row
				}
				if n := tb.fake.callCount() - calls; n != want {
					t.Errorf("run %d made %d calls, want %d", inv, n, want)
				}
				if inv > 1 {
					retry, capped := half, 0
					if inv > maxRounds {
						retry, capped = 0, half
					}
					if c := got.counts; c.Done != half || c.Retry != retry || c.Capped != capped {
						t.Errorf("run %d counts %+v, want %d done, %d to retry, %d capped",
							inv, c, half, retry, capped)
					}
				}
				for i, r := range got.results {
					isBeta := tb.jobs()[i].Parts[1] == "beta"
					s := decode(t, r)
					if isBeta && (s.Error == "" || r.Round != min(inv, maxRounds)) {
						t.Errorf("run %d: beta job %d is %+v, want the error row of round %d",
							inv, i, r, min(inv, maxRounds))
					}
					if !isBeta && (s.Answer == "" || r.Round != 1) {
						t.Errorf("run %d: alpha job %d is %+v, want round 1's answer", inv, i, r)
					}
				}
			}
		})
	}
}

// TestBatchRetriesErrorRows: a rerun asks each job that ended in an error
// row again, as a new round, and asks no job that has a result.
func TestBatchRetriesErrorRows(t *testing.T) {
	tb := newTestBatch(t)
	tb.fake.set("first", "beta")
	first := tb.mustRun(t)

	tb.fake.set("second") // the provider answers beta now
	calls := tb.fake.callCount()
	second := tb.mustRun(t)
	half := len(tb.jobs()) / 2
	if n := tb.fake.callCount() - calls; n != half {
		t.Errorf("rerun made %d calls, want once per error row: %d", n, half)
	}
	for i, r := range second.results {
		if tb.jobs()[i].Parts[1] == "beta" {
			if r.Round != 2 || decode(t, r).Answer != "second: round 2" {
				t.Errorf("beta job %d is %+v, want round 2's answer", i, r)
			}
		} else if string(r.Output) != string(first.results[i].Output) {
			t.Errorf("alpha job %d changed: %s, was %s", i, r.Output, first.results[i].Output)
		}
	}
}

// TestBatchContinuesCutRound: a round a kill cuts short is the same round
// on the next rerun, not a new one, and until it ends the error row of the
// round before stands for the job.
func TestBatchContinuesCutRound(t *testing.T) {
	tb := newTestBatch(t)
	tb.workers = 1 // one call at a time, so the kill cuts exactly one call short
	tb.fake.set("first", "beta")
	tb.mustRun(t)
	half := len(tb.jobs()) / 2

	tb.fake.set("second")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	base := tb.fake.callCount()
	tb.fake.onCall = func(ctx context.Context, n int) error {
		if n == base+1 {
			cancel()
			return ctx.Err()
		}
		return nil
	}
	killed, err := tb.run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := tb.fake.callCount() - base; n != 1 {
		t.Fatalf("killed rerun made %d calls, want 1", n)
	}
	for i, r := range killed.results {
		if tb.jobs()[i].Parts[1] == "beta" &&
			(!r.Pending || r.Round != 1 || decode(t, r).Error == "") {
			t.Errorf("beta job %d during round 2 is %+v, want round 1's error row, pending", i, r)
		}
	}
	tb.fake.onCall = nil

	calls := tb.fake.callCount()
	got := tb.mustRun(t)
	if got.counts.Done != half || got.counts.ToAsk != half {
		t.Errorf("counts %+v, want %d done and %d left to ask in round 2", got.counts, half, half)
	}
	if n := tb.fake.callCount() - calls; n != half {
		t.Errorf("rerun made %d calls, want once per job in round 2: %d", n, half)
	}
	for i, job := range tb.jobs() {
		if job.Parts[1] != "beta" {
			continue
		}
		if s, _ := tb.roundStatus(t, job, 2); s != workflow.StatusCompleted {
			t.Errorf("job %d round 2 is %q, want completed", i, s)
		}
		if _, found := tb.roundStatus(t, job, 3); found {
			t.Errorf("job %d has a round 3, want round 2 continued", i)
		}
		if r := got.results[i]; r.Round != 2 || decode(t, r).Answer != "second: round 2" {
			t.Errorf("beta job %d is %+v, want round 2's answer", i, r)
		}
	}
}

// TestBatchLowersMaxRounds: a cap lowered below the rounds a job has had
// stops its retries without losing its last error row, and raising it
// again lets the next round start.
func TestBatchLowersMaxRounds(t *testing.T) {
	tb := newTestBatch(t)
	tb.fake.set("only", "beta")
	half := len(tb.jobs()) / 2
	beta := tb.jobs()[2] // m1 beta rep1
	for _, step := range []struct {
		maxRounds, calls, rounds int
	}{
		{3, len(tb.jobs()), 1}, // round 1 of every job
		{3, half, 2},           // round 2 of the beta jobs
		{1, 0, 2},              // lowered: at the cap, nothing asked
		{3, half, 3},           // raised again: round 3
	} {
		tb.maxRounds = step.maxRounds
		calls := tb.fake.callCount()
		got := tb.mustRun(t)
		if n := tb.fake.callCount() - calls; n != step.calls {
			t.Errorf("max rounds %d: made %d calls, want %d", step.maxRounds, n, step.calls)
		}
		_, errRows, _ := tally(t, got.results)
		if errRows != half {
			t.Fatalf("max rounds %d: %d error rows, want %d", step.maxRounds, errRows, half)
		}
		for i, r := range got.results {
			if tb.jobs()[i].Parts[1] == "beta" && r.Round != step.rounds {
				t.Errorf("max rounds %d: beta job %d is from round %d, want %d",
					step.maxRounds, i, r.Round, step.rounds)
			}
		}
		if _, found := tb.roundStatus(t, beta, step.rounds+1); found {
			t.Errorf("max rounds %d: beta has a round %d", step.maxRounds, step.rounds+1)
		}
	}
}

// TestBatchSavesFinishedCallAtCancel: a call that returned its value is
// saved though the context ended as it ran, so the resume does not ask
// that round again.
func TestBatchSavesFinishedCallAtCancel(t *testing.T) {
	tb := newTestBatch(t)
	tb.workers = 1 // one call at a time, so the stop lands in exactly one
	tb.cases = []string{"beta"}
	tb.fake.set("only", "beta")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tb.fake.onCall = func(context.Context, int) error {
		cancel() // the stop lands while the call is under way; it still gets its error row
		return nil
	}
	first, err := tb.run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	asked := -1
	for i, r := range first.results {
		if !r.Pending {
			asked = i
		}
	}
	if n := tb.fake.callCount(); n != 1 || asked < 0 {
		t.Fatalf("the stopped run made %d calls and saved job %d, want 1 call, saved", n, asked)
	}
	if s, found := tb.roundStatus(t, tb.jobs()[asked], 1); !found || s != workflow.StatusCompleted {
		t.Fatalf("round 1 is %q (found %v), want completed with its error row", s, found)
	}

	tb.fake.onCall = nil
	tb.maxRounds = 1 // a rerun may not start round 2, so any call asks round 1 again
	got := tb.mustRun(t)
	if n := tb.fake.callCount() - 1; n != len(tb.jobs())-1 {
		t.Errorf("resume made %d calls, want one per job the stop kept from starting: %d",
			n, len(tb.jobs())-1)
	}
	if r := got.results[asked]; r.Round != 1 || decode(t, r).Error == "" {
		t.Errorf("job %d is %+v, want round 1's error row", asked, r)
	}
}

// TestBatchRetriesFailedRun: a round whose run the engine failed, here
// through a panic in the call, shows as a fault, and the next rerun asks
// it again as round 2.
func TestBatchRetriesFailedRun(t *testing.T) {
	tb := newTestBatch(t)
	tb.workers = 1
	tb.fake.onCall = func(_ context.Context, n int) error {
		if n == 1 {
			panic("fake: provider client broke")
		}
		return nil
	}
	first := tb.mustRun(t)
	broke := -1
	for i, r := range first.results {
		if r.Fault != "" {
			broke = i
		}
	}
	if done, errRows, _ := tally(t, first.results); done != len(tb.jobs())-1 || errRows != 1 ||
		broke < 0 {
		t.Fatalf(
			"first run: %d done, %d error rows, want %d and 1 fault",
			done,
			errRows,
			len(tb.jobs())-1,
		)
	}
	if r := first.results[broke]; r.Round != 1 ||
		!strings.Contains(r.Fault, "provider client broke") {
		t.Errorf("fault %+v, want round 1 and the panic", r)
	}
	job := tb.jobs()[broke]
	if s, _ := tb.roundStatus(t, job, 1); s != workflow.StatusFailed {
		t.Errorf("round 1 of job %d is %q, want failed", broke, s)
	}

	tb.fake.onCall = nil
	calls := tb.fake.callCount()
	second := tb.mustRun(t)
	if n := tb.fake.callCount() - calls; n != 1 {
		t.Errorf("rerun made %d calls, want 1", n)
	}
	if second.counts.Retry != 1 {
		t.Errorf("rerun counts %+v, want 1 to retry", second.counts)
	}
	if r := second.results[broke]; r.Round != 2 || r.Fault != "" || decode(t, r).Answer == "" {
		t.Errorf("job %d after the rerun is %+v, want round 2's answer", broke, r)
	}
}

// TestOpenLocksDir: while one batch has a directory open, a second Open of
// it fails at once, naming it; once the first closes, it opens again.
func TestOpenLocksDir(t *testing.T) {
	tb := newTestBatch(t)
	first, err := evalbatch.Open(tb.config())
	if err != nil {
		t.Fatal(err)
	}
	_, err = evalbatch.Open(tb.config())
	if err == nil || !strings.Contains(err.Error(), "another run holds "+tb.dir) ||
		!strings.Contains(err.Error(), "pick a new -out") {
		t.Fatalf("second Open returned %v, want a refusal naming %s and -out", err, tb.dir)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := evalbatch.Open(tb.config())
	if err != nil {
		t.Fatalf("Open after the first closed returned %v", err)
	}
	if err := again.Close(); err != nil {
		t.Fatal(err)
	}
	if n := tb.fake.callCount(); n != 0 {
		t.Errorf("Open and Close made %d calls", n)
	}
}

func TestBatchRefusesChangedBatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(tb *testBatch)
		names  string // in the refusal: what changed
	}{
		{"prompt", func(tb *testBatch) { tb.fp.Prompt = "p2" }, "the prompt changed"},
		{"case text", func(tb *testBatch) {
			tb.fp.Cases = map[string]string{"alpha": "a1", "beta": "b2"}
		}, "case beta: its text changed"},
		{"case dropped", func(tb *testBatch) {
			tb.cases, tb.fp.Cases = []string{"alpha"}, map[string]string{"alpha": "a1"}
		}, "case beta is not selected"},
		{"no batch.json", func(tb *testBatch) {
			if err := os.Remove(filepath.Join(tb.dir, "batch.json")); err != nil {
				panic(err)
			}
		}, "holds job state but no batch.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tb := newTestBatch(t)
			tb.mustRun(t)
			batchFile := filepath.Join(tb.dir, "batch.json")
			calls := tb.fake.callCount()
			tc.change(tb)
			before, _ := os.ReadFile(batchFile)
			_, err := tb.run(context.Background())
			if err == nil || !strings.Contains(err.Error(), "pick a new -out") ||
				!strings.Contains(err.Error(), tc.names) {
				t.Fatalf(
					"resume of a changed batch returned %v, want a refusal saying %q",
					err,
					tc.names,
				)
			}
			if n := tb.fake.callCount(); n != calls {
				t.Errorf("refused resume made %d calls", n-calls)
			}
			if after, _ := os.ReadFile(batchFile); string(after) != string(before) {
				t.Errorf("refused resume rewrote batch.json:\n%s\nwas\n%s", after, before)
			}
			if _, err := evalbatch.Open(tb.config()); strings.Contains(
				fmt.Sprint(err),
				"another run holds",
			) {
				t.Errorf("a refused Open kept the lock: %v", err)
			}
		})
	}
}

// TestBatchAddsJobs: a rerun may add jobs; it asks only those, and the
// saved ones keep what they had.
func TestBatchAddsJobs(t *testing.T) {
	tb := newTestBatch(t)
	tb.cases, tb.fp.Cases = []string{"alpha"}, map[string]string{"alpha": "a1"}
	first := tb.mustRun(t)

	tb.cases, tb.fp.Cases = []string{
		"alpha",
		"beta",
	}, map[string]string{
		"alpha": "a1",
		"beta":  "b1",
	}
	tb.fake.set("second")
	calls := tb.fake.callCount()
	got := tb.mustRun(t)
	if n := tb.fake.callCount() - calls; n != len(first.results) {
		t.Errorf("rerun made %d calls, want one per added job: %d", n, len(first.results))
	}
	if got.counts.Done != len(first.results) || got.counts.ToAsk != len(first.results) {
		t.Errorf(
			"rerun counts %+v, want %d done and %d left to ask",
			got.counts,
			len(first.results),
			len(first.results),
		)
	}
	for i, job := range tb.jobs() {
		s := decode(t, got.results[i])
		if job.Parts[1] == "alpha" && s.Answer != "first: round 1" ||
			job.Parts[1] == "beta" && s.Answer != "second: round 1" {
			t.Errorf("job %d %v is %+v", i, job.Parts, s)
		}
	}
}

// TestBatchKeepsFirstStart: Started is the first invocation's start on
// every rerun.
func TestBatchKeepsFirstStart(t *testing.T) {
	tb := newTestBatch(t)
	tb.started = time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	first := tb.mustRun(t)
	tb.started = tb.started.Add(time.Hour)
	second := tb.mustRun(t)
	want := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	if !first.started.Equal(want) || !second.started.Equal(want) || first.resumed ||
		!second.resumed {
		t.Errorf("started %v then %v (resumed %v then %v), want %v both times, the second resumed",
			first.started, second.started, first.resumed, second.resumed, want)
	}
}

func TestOpenRefusesDuplicateJobs(t *testing.T) {
	tb := newTestBatch(t)
	cfg := tb.config()
	cfg.Jobs = append(cfg.Jobs, evalbatch.Job{Parts: []string{"m1", "alpha"}, Rep: 1})
	if _, err := evalbatch.Open(cfg); err == nil ||
		!strings.Contains(err.Error(), "have one run id") {
		t.Fatalf("Open with a job twice returned %v, want a refusal", err)
	}
	tb.mustRun(t) // the refused Open let go of the directory
}

func TestCountsString(t *testing.T) {
	c := evalbatch.Counts{Jobs: 8, Done: 4, Retry: 2, Capped: 1, ToAsk: 1, MaxRounds: 3}
	const want = "8 jobs: 4 done, 2 to retry, 1 at the cap of 3 rounds, 1 left to ask"
	if got := c.String(); got != want {
		t.Errorf("Counts.String = %q, want %q", got, want)
	}
}

func TestChangedIDs(t *testing.T) {
	same := func(was, is int) string {
		if was == is {
			return ""
		}
		return fmt.Sprintf("it is %d, was %d", is, was)
	}
	for _, tc := range []struct {
		name       string
		saved, now map[string]int
		want       string
	}{
		{"same", map[string]int{"a": 1}, map[string]int{"a": 1}, ""},
		{"added", map[string]int{"a": 1}, map[string]int{"a": 1, "b": 2}, ""},
		{"dropped", map[string]int{"a": 1, "b": 2}, map[string]int{"a": 1}, "arm b is not selected"},
		{
			"changed, in id order",
			map[string]int{"b": 1, "a": 1},
			map[string]int{"a": 2, "b": 3},
			"arm a: it is 2, was 1; arm b: it is 3, was 1",
		},
	} {
		if got := strings.Join(evalbatch.ChangedIDs("arm", tc.saved, tc.now, same), "; "); got != tc.want {
			t.Errorf("%s: ChangedIDs = %q, want %q", tc.name, got, tc.want)
		}
	}
}
