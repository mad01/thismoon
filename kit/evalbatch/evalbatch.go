// Package evalbatch runs the paid calls of an eval as a batch that
// survives a stop. The caller gives an output directory, its jobs and a
// function that makes one job's call. The package asks every job, saves
// what each call returned the moment it lands, and on a rerun into the
// same directory asks only what is left.
//
// A job is one unit of paid work, such as one case on one model at one
// rep. A round is one try at a job: a flat kit/workflow run with one step,
// the call. The first run of a job is round 1.
//
// The guarantees:
//
//   - A stop (the end of the context given to Drive, a kill, a crash)
//     loses only the calls in flight. A call that finished is saved, even
//     when the stop lands as it returns. A call the stop cut short is not
//     counted as a try: its round goes on as the same round on the next
//     rerun.
//   - A job whose latest round gave a result is never asked again.
//   - A job whose latest round gave an error row, or whose run failed, gets
//     one new round per rerun until it has had MaxRounds. At the cap it
//     keeps its last error row. MaxRounds may change between reruns.
//   - One process at a time works in a directory. Open fails at once when
//     another process holds it.
//   - A rerun may add jobs. Open refuses it when the fingerprint says the
//     saved jobs would be asked with something else, and names what
//     changed.
//
// The package owns three entries in the directory: state/, the
// kit/workflow store with one run per round; batch.json, the fingerprint
// and when the first invocation started; and batch.lock. Everything else
// there, such as rows, traces and a summary, is the caller's. What a call
// saves is opaque JSON to the package: the caller decides its shape, and
// says through Config.ErrorRow which saved values are error rows.
//
//	b, err := evalbatch.Open(evalbatch.Config{
//		Dir: dir, Workers: 4, MaxRounds: evalbatch.DefaultMaxRounds, Jobs: jobs,
//		Fingerprint: def, Resumable: resumable, Call: ask, ErrorRow: isErrorRow,
//	})
//	if err != nil {
//		return err
//	}
//	defer b.Close()
//	driveErr := b.Drive(ctx)       // nil when ctx ends; Collect then shows what is pending
//	results, err := b.Collect()   // one Result per job, in job order
package evalbatch

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"

	"github.com/mad01/thismoon/kit/workflow"
)

// DefaultMaxRounds is the rounds a job that keeps ending in an error row
// gets by default: the first run and two reruns.
const DefaultMaxRounds = 3

// A run directory's state holds these names, so they stay as they are.
const (
	jobFlow  = "ask-job" // the workflow every round of a job runs
	callStep = "ask"     // its one step, the paid call
)

// Config is what a batch is opened with. Call, ErrorRow and Resumable are
// required.
type Config struct {
	// Dir is the output directory. Open makes it when it is missing.
	Dir string
	// DirFlag is the flag that names Dir, such as "-out". A refusal tells
	// the user to pick a new one; empty says "directory".
	DirFlag string
	// Started is when this invocation started; zero means now. A rerun
	// keeps the first invocation's start (Batch.Started).
	Started time.Time
	// Workers is how many calls Drive makes at once; below 1 means 1.
	Workers int
	// MaxRounds is how many rounds a job that keeps ending in an error row
	// gets; below 1 means 1.
	MaxRounds int
	// Jobs are the batch's jobs. Collect returns their results in this
	// order, and Call names a job by its index here.
	Jobs []Job
	// Fingerprint is what the jobs are asked with, such as a prompt hash,
	// a backend and a hash of each case. It must marshal to a JSON object
	// with no "started" field: batch.json saves it with the start time
	// added last.
	Fingerprint any
	// Resumable names each way Fingerprint differs from saved, the
	// batch.json a rerun found, such that the saved results would not hold
	// for it. Any name refuses the rerun. A rerun may add jobs, so an entry
	// only Fingerprint has is no difference (ChangedIDs).
	Resumable func(saved json.RawMessage) ([]string, error)
	// Call makes the paid call of a round of Jobs[job] and returns what the
	// round saves: a result or an error row. Drive runs up to Workers
	// calls at once. An error returned after ctx ended is a call cut
	// short: the try is not counted, and the next rerun asks the round
	// again. So a call that got its answer as ctx ended returns that
	// answer, not an error. An error while ctx is alive fails the round's
	// run (Result.Fault).
	Call func(ctx context.Context, job, round int) (any, error)
	// ErrorRow reports whether saved, what a round saved, is an error row:
	// a finished try that gave no result.
	ErrorRow func(saved json.RawMessage) (bool, error)
}

// Batch is an open output directory and the plan of its jobs' rounds.
type Batch struct {
	cfg     Config
	lock    *flock.Flock // the directory's lock, held from Open to Close
	eng     *workflow.Engine
	jobs    []job          // by index in cfg.Jobs
	byID    map[string]int // job index by the run id of its round
	started time.Time
	resumed bool
	counts  Counts
}

// job is a job and the round Open planned for it.
type job struct {
	Job
	round int    // the round this invocation runs or reads
	id    string // that round's run id
	// standing is the latest finished round before round, set when this
	// invocation continues or retries the job. It stands for the job
	// until round finishes.
	standing Result
}

// startInput is a round's start input, saved so a state file names the
// job and round it holds.
type startInput struct {
	Parts []string `json:"parts"`
	Rep   int      `json:"rep"`
	Round int      `json:"round"`
}

// Result is what a job has to show: what its latest finished round saved.
type Result struct {
	// Round is the round Output or Fault is from; 0 when no round of the
	// job has finished.
	Round int
	// Output is what the round saved: a result or an error row.
	Output json.RawMessage
	// Fault is set instead of Output when the round's run failed, such as
	// from a panic in Call: the engine's reason. It counts as an error row.
	Fault string
	// Pending is set when the job's current round has not finished.
	// Round, Output and Fault are then the round before, the error row
	// that stands for the job until the current round ends.
	Pending bool
}

// Counts is what Open found for the jobs, for the start line of a rerun.
type Counts struct {
	Jobs      int
	Done      int // the latest round gave a result
	Retry     int // the latest round gave an error row; a new round starts
	Capped    int // the latest round gave an error row and was the last
	ToAsk     int // no round yet, or one a stop cut short
	MaxRounds int
}

// String is the start line: how many jobs are in each state.
func (c Counts) String() string {
	return fmt.Sprintf("%d jobs: %d done, %d to retry, %d at the cap of %d rounds, %d left to ask",
		c.Jobs, c.Done, c.Retry, c.Capped, c.MaxRounds, c.ToAsk)
}

// Open locks the output directory until Close, claims its batch.json,
// picks the round of every job and starts a run for each round that has
// none. A round whose run exists keeps it, finished or not. On an error
// Open holds nothing.
func Open(cfg Config) (*Batch, error) {
	if cfg.Call == nil || cfg.ErrorRow == nil || cfg.Resumable == nil {
		return nil, errors.New("evalbatch: a Config needs Call, ErrorRow and Resumable")
	}
	cfg.MaxRounds = max(cfg.MaxRounds, 1)
	b := &Batch{cfg: cfg, started: cfg.Started}
	if b.started.IsZero() {
		b.started = time.Now()
	}
	if err := os.MkdirAll(cfg.Dir, 0o755); err != nil {
		return nil, err
	}
	if err := b.lockDir(); err != nil {
		return nil, err
	}
	if err := b.open(); err != nil {
		return nil, errors.Join(err, b.Close())
	}
	return b, nil
}

func (b *Batch) open() error {
	if err := b.claim(); err != nil {
		return err
	}
	store, err := workflow.NewFileStore(filepath.Join(b.cfg.Dir, stateDir))
	if err != nil {
		return err
	}
	b.eng = workflow.New(store, workflow.Config{Workers: b.cfg.Workers})
	if err := b.eng.Register(jobFlow, b.flow); err != nil {
		return err
	}
	if err := b.plan(); err != nil {
		return err
	}
	for _, j := range b.jobs {
		in := startInput{Parts: j.Parts, Rep: j.Rep, Round: j.round}
		if _, err := b.eng.Start(jobFlow, j.id, in); err != nil {
			return err
		}
	}
	return nil
}

// plan picks the round of every job (planRound) and counts what it found.
func (b *Batch) plan() error {
	b.jobs = make([]job, len(b.cfg.Jobs))
	b.byID = make(map[string]int, len(b.jobs))
	b.counts = Counts{Jobs: len(b.jobs), MaxRounds: b.cfg.MaxRounds}
	first := make(map[string]int, len(b.jobs)) // job index by its round 1 id
	for i, jb := range b.cfg.Jobs {
		id := jb.RunID(1)
		if k, ok := first[id]; ok {
			return fmt.Errorf("evalbatch: jobs %d and %d have one run id, %s", k, i, id)
		}
		first[id] = i
		b.jobs[i].Job = jb
		state, err := planRound(b.eng, &b.jobs[i], b.cfg.MaxRounds, b.cfg.ErrorRow)
		if err != nil {
			return err
		}
		b.counts.add(state)
		b.byID[b.jobs[i].id] = i
	}
	return nil
}

// Started is when the first invocation on the directory started: this
// invocation's start unless batch.json held an earlier one.
func (b *Batch) Started() time.Time { return b.started }

// Resumed reports whether the directory held a batch already.
func (b *Batch) Resumed() bool { return b.resumed }

// Counts is what Open found for the jobs.
func (b *Batch) Counts() Counts { return b.counts }

// flow is the workflow of one round of a job: one step that makes the call
// and saves what it returned. An error row is saved like a result, so the
// run completes with it, and a rerun may start a new round for it.
func (b *Batch) flow(r *workflow.Run) error {
	i, ok := b.byID[r.ID()]
	if !ok {
		return fmt.Errorf("evalbatch: run %s is not a job of this batch", r.ID())
	}
	round := b.jobs[i].round
	// One try: a caller retries a transient failure inside Call, and a
	// second layer of tries would multiply the paid calls.
	saved, err := workflow.Step(r, callStep, func(ctx context.Context) (json.RawMessage, error) {
		v, err := b.cfg.Call(ctx, i, round)
		if err != nil {
			return nil, err
		}
		return json.Marshal(v)
	}, workflow.Retry{Tries: 1})
	if err != nil {
		return err
	}
	return r.SetOutput(saved)
}

// Drive asks the round of every job until each has finished or ctx ends;
// it returns nil when ctx ends. A round's run is one step with no wait, so
// a Tick finishes each run it advances, and one a store fault left running
// is tried on the next Tick. A Tick that finishes no round ends Drive with
// its error, so a lasting fault cannot spin it.
func (b *Batch) Drive(ctx context.Context) error {
	pending := -1
	for {
		_, tickErr := b.eng.Tick(ctx)
		if ctx.Err() != nil {
			return nil
		}
		results, err := b.Collect()
		if err != nil {
			return err
		}
		n := 0
		for _, r := range results {
			if r.Pending {
				n++
			}
		}
		if n == 0 {
			return nil
		}
		if n == pending {
			return fmt.Errorf("%d of %d jobs did not finish: %w",
				n, len(b.jobs), cmp.Or(tickErr, errors.New("no job run is due")))
		}
		pending = n
	}
}

// Collect returns one Result per job, in job order: what its current round
// saved once that round has finished, or else the round before it.
func (b *Batch) Collect() ([]Result, error) {
	out := make([]Result, len(b.jobs))
	for i, j := range b.jobs {
		in, found, err := b.eng.Find(j.id)
		if err != nil {
			return nil, err
		}
		if !found || !in.Status.Finished() {
			out[i] = j.standing
			out[i].Pending = true
			continue
		}
		out[i] = resultOf(in, j.round)
	}
	return out, nil
}
