package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/mad01/thismoon/kit/evalbatch"
	"github.com/mad01/thismoon/kit/llm"
	"github.com/mad01/thismoon/tools/humanizer/internal/judge"
)

// batch is one selection's jobs, asked as a kit/evalbatch batch in the run
// directory: the package keeps each round of a job as a durable run, so a
// finished round's call is saved once and survives a kill, and a rerun
// gives a job whose latest round ended in an error row a new round, until
// the job has had -max-rounds. This file holds what a round saves, how a
// job is asked and logged, and how the saved calls become rows.
type batch struct {
	backend       string // the name of the backend every job goes through
	dir           string // the run directory
	traceDir      string
	arms          []Arm // the selected arms, in -arms order
	selectBackend func(llm.Options) (llm.Backend, error)
	jobs          []job
	started       time.Time // when this invocation started

	logMu sync.Mutex // keeps each job's progress line whole
}

// jobResult is what a round of a job saves: what the paid call returned,
// or the error row of a job that produced no verdict. It holds no grade:
// collect builds the row with the case as it is now (job.row), so a label
// edit or a price change needs no new call.
type jobResult struct {
	Call *callRecord `json:"call,omitempty"`
	Err  *ErrRow     `json:"error,omitempty"`
}

// callRecord is what a job's paid call returned: the judge's verdict and
// the call data its row carries.
type callRecord struct {
	Answer           judge.Verdict `json:"answer"`
	Model            string        `json:"model"` // the model the backend served
	PromptTokens     int           `json:"prompt_tokens"`
	CompletionTokens int           `json:"completion_tokens"`
	ReasoningTokens  int           `json:"reasoning_tokens"`
	LatencyMS        int64         `json:"latency_ms"` // the last HTTP call's
	Attempts         int           `json:"attempts"`
	Trace            string        `json:"trace"`
}

// open opens the run directory as a batch of b's jobs, fingerprinted by
// what they are sent (batchDef): it locks the directory until the batch
// closes, refuses a resume that would send the saved jobs something else,
// and starts the round each job asks now.
func (b *batch) open(workers, maxRounds int) (*evalbatch.Batch, error) {
	def := b.def()
	jobs := make([]evalbatch.Job, len(b.jobs))
	for i, j := range b.jobs {
		jobs[i] = j.key()
	}
	return evalbatch.Open(evalbatch.Config{
		Dir: b.dir, DirFlag: "-out", Started: b.started, Workers: workers, MaxRounds: maxRounds,
		Jobs: jobs, Fingerprint: def,
		Resumable: func(saved json.RawMessage) ([]string, error) { return resumable(saved, def) },
		Call:      b.ask, ErrorRow: isErrorRow,
	})
}

// key is j in the batch: its arm, case and rep, which name its runs.
func (j job) key() evalbatch.Job {
	return evalbatch.Job{Parts: []string{j.arm.ID, j.c.ID}, Rep: j.rep}
}

// ask makes the paid call of round round of b.jobs[i], logs its line and
// returns what the round saves. A call the end of ctx cut short (cutShort)
// returns the context's error instead, so the batch neither counts nor
// saves that try, and asks it again on resume. A call that finished is
// saved even when ctx ended as it returned, so a resume does not pay for
// it again.
func (b *batch) ask(ctx context.Context, i, round int) (any, error) {
	j := b.jobs[i]
	j.round = round
	o := b.call(ctx, j)
	if cutShort(ctx, o.err, o.calls) {
		return nil, ctx.Err()
	}
	res := b.record(j, o)
	b.logJob(j, res)
	return res, nil
}

func (b *batch) logJob(j job, res jobResult) {
	b.logMu.Lock()
	defer b.logMu.Unlock()
	rep := fmt.Sprintf("rep%d", j.rep)
	if j.round > 1 {
		rep += fmt.Sprintf(" round%d", j.round)
	}
	if res.Call != nil {
		fmt.Fprintf(os.Stderr, "%-12s %-40s %s %-12s %.2f %5dms\n",
			j.arm.ID, j.c.ID, rep, res.Call.Answer.Verdict, res.Call.Answer.Confidence,
			res.Call.LatencyMS)
		return
	}
	fmt.Fprintf(os.Stderr, "%-12s %-40s %s ERROR %s: %s\n",
		j.arm.ID, j.c.ID, rep, res.Err.Class, res.Err.Error)
}

// batchResults is what collect read: one row or error row per job that
// has one, and the count of jobs whose round has not finished.
type batchResults struct {
	rows    []Row    // in results.jsonl order
	errs    []ErrRow // in job order
	pending int
}

// collect reads each job's result from the batch: the row, built from the
// saved call with the case as it is now, or the error row. A job whose new
// round has not finished keeps the error row of the round before, so
// errors.jsonl holds it until the new round replaces it.
func (b *batch) collect(bt *evalbatch.Batch) (batchResults, error) {
	results, err := bt.Collect()
	if err != nil {
		return batchResults{}, err
	}
	var out batchResults
	for i, r := range results {
		if r.Pending {
			out.pending++
		}
		if r.Round == 0 {
			continue // no round of the job has finished
		}
		res, err := resultOf(b.jobs[i], r)
		if err != nil {
			return batchResults{}, err
		}
		if res.Call != nil {
			out.rows = append(out.rows, b.jobs[i].row(*res.Call))
		} else {
			out.errs = append(out.errs, *res.Err)
		}
	}
	sortRows(out.rows)
	return out, nil
}

// resultOf reads r, the latest finished round of j: the saved call or
// error row, or for a run that failed, which a job's own errors never
// cause, an error row of class "workflow". An error row carries the
// rounds j has finished.
func resultOf(j job, r evalbatch.Result) (jobResult, error) {
	res := jobResult{Err: &ErrRow{
		ID: j.c.ID, Variant: j.arm.ID, Rep: j.rep, Class: "workflow", Error: r.Fault,
	}}
	if r.Fault == "" {
		var err error
		if res, err = decodeResult(r.Output); err != nil {
			return jobResult{}, fmt.Errorf("job %s %s rep%d: %w", j.arm.ID, j.c.ID, j.rep, err)
		}
	}
	if res.Call == nil {
		res.Err.Rounds = r.Round
	}
	return res, nil
}

// decodeResult reads what a round saved.
func decodeResult(saved json.RawMessage) (jobResult, error) {
	var res jobResult
	if err := json.Unmarshal(saved, &res); err != nil {
		return jobResult{}, fmt.Errorf("decode result: %w", err)
	}
	if res.Call == nil && res.Err == nil {
		return jobResult{}, errors.New("finished with no result")
	}
	return res, nil
}

// isErrorRow reports whether saved, what a round saved, is an error row.
func isErrorRow(saved json.RawMessage) (bool, error) {
	res, err := decodeResult(saved)
	if err != nil {
		return false, err
	}
	return res.Call == nil, nil
}
