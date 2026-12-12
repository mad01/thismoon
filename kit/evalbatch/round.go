package evalbatch

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mad01/thismoon/kit/workflow"
)

// maxRunID is kit/workflow's longest run id.
const maxRunID = 128

// Job is one unit of paid work, named by what tells it apart. Two jobs of
// one batch differ in Parts or Rep.
type Job struct {
	// Parts tell the job apart, such as its model and case ids. Joined
	// with '.', they start its run ids, and the exact parts are hashed
	// into them.
	Parts []string
	Rep   int
}

// RunID returns the run id of round round of j: a readable, lower-cased
// slug of j's parts, then ".r<rep>-" and a hash of the exact parts and
// rep, so two jobs whose parts fold to one slug still get two ids, then
// ".round<n>" from round 2. Round 1 has no round part, so it keeps the id
// a run from before rounds holds. A round gets the same id in every
// process, which is how a rerun finds it, and the id fits kit/workflow's
// rule.
func (j Job) RunID(round int) string {
	var key []byte
	for _, p := range j.Parts {
		key = fmt.Appendf(key, "%q ", p)
	}
	sum := sha256.Sum256(fmt.Appendf(key, "%d", j.Rep))
	suffix := fmt.Sprintf(".r%d-%s", j.Rep, hex.EncodeToString(sum[:8]))
	if round > 1 {
		suffix += fmt.Sprintf(".round%d", round)
	}
	prefix := idSlug(strings.Join(j.Parts, "."))
	return prefix[:min(len(prefix), maxRunID-len(suffix))] + suffix
}

// idSlug lower-cases s and turns each byte a run id cannot hold into '-',
// with a leading "j" when s would start with a separator.
func idSlug(s string) string {
	slug := []byte(strings.ToLower(s))
	for i, c := range slug {
		if !isIDByte(c) {
			slug[i] = '-'
		}
	}
	if len(slug) == 0 || slug[0] == '.' || slug[0] == '_' || slug[0] == '-' {
		slug = append([]byte("j"), slug...)
	}
	return string(slug)
}

// isIDByte reports whether a run id can hold c.
func isIDByte(c byte) bool {
	return 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '.' || c == '_' || c == '-'
}

// roundState is what planRound found for a job.
type roundState int

const (
	roundToAsk  roundState = iota // no round yet, or one a stop cut short
	roundDone                     // the latest round gave a result
	roundRetry                    // the latest round gave an error row; a new round starts
	roundCapped                   // the latest round gave an error row, and it was the last
)

func (c *Counts) add(s roundState) {
	switch s {
	case roundToAsk:
		c.ToAsk++
	case roundDone:
		c.Done++
	case roundRetry:
		c.Retry++
	case roundCapped:
		c.Capped++
	}
}

// runFinder is the part of the engine planRound reads.
type runFinder interface {
	Find(id string) (workflow.Info, bool, error)
}

// planRound points j at the round this invocation runs or reads, from its
// rounds on disk. With none, j starts round 1. A round a stop cut short
// goes on as the same round. A round that gave a result is done. A round
// that gave an error row, or whose run failed, is followed by a new one
// until j has had maxRounds. So one invocation starts at most one new
// round per job. While a continued or new round runs, the round before it
// stands for j (job.standing).
func planRound(
	f runFinder, j *job, maxRounds int, errorRow func(json.RawMessage) (bool, error),
) (roundState, error) {
	runs, err := jobRounds(f, j.Job)
	if err != nil {
		return 0, err
	}
	n := len(runs)
	cut := n > 0 && !runs[n-1].Status.Finished()
	last := n // the latest round that finished
	if cut {
		last--
	}
	var res Result
	failed := false
	if last > 0 {
		res = resultOf(runs[last-1], last)
		if failed, err = res.failed(errorRow); err != nil {
			return 0, fmt.Errorf("evalbatch: job %s: %w", runs[last-1].ID, err)
		}
	}
	state := roundRetry
	switch {
	case n == 0:
		j.round, state = 1, roundToAsk
	case cut:
		j.round, j.standing, state = n, res, roundToAsk
	case !failed:
		j.round, state = n, roundDone
	case n >= maxRounds:
		j.round, state = n, roundCapped
	default:
		j.round, j.standing = n+1, res
	}
	j.id = j.RunID(j.round)
	return state, nil
}

// jobRounds returns the runs of j's rounds, round 1 first, so the last is
// its latest round. A round starts only after the round before it
// finished, so the rounds on disk have no gaps and the probe stops at the
// first round with no run. It reads past the cap, so a cap lowered between
// reruns still finds the rounds a higher cap allowed.
func jobRounds(f runFinder, j Job) ([]workflow.Info, error) {
	var runs []workflow.Info
	for {
		in, found, err := f.Find(j.RunID(len(runs) + 1))
		if err != nil {
			return nil, err
		}
		if !found {
			return runs, nil
		}
		runs = append(runs, in)
	}
}

// resultOf is the result of in, the finished run of a job's round round.
func resultOf(in workflow.Info, round int) Result {
	if in.Status == workflow.StatusCompleted {
		return Result{Round: round, Output: in.Output}
	}
	return Result{Round: round, Fault: cmp.Or(in.Error, "the run is "+string(in.Status))}
}

// failed reports whether r is an error row: a failed run, or a saved value
// errorRow calls one.
func (r Result) failed(errorRow func(json.RawMessage) (bool, error)) (bool, error) {
	if r.Fault != "" {
		return true, nil
	}
	return errorRow(r.Output)
}
