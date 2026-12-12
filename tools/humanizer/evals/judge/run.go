package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mad01/thismoon/kit/llm"
	"github.com/mad01/thismoon/tools/humanizer/internal/judge"
)

const (
	callTimeout = 90 * time.Second
	maxAttempts = 3
	// maxWorkers caps -workers. The eval runs on a laptop, and each worker
	// holds a network call open and makes synced saves to the state store.
	maxWorkers = 8
	// judgeBackend is the backend every arm goes through: the arm model ids
	// are OpenRouter's.
	judgeBackend = llm.OpenRouter
)

// Arm is one judge configuration under test. All arms go through OpenRouter
// and the production judge.Run path; only the model and the two optional
// request knobs differ.
type Arm struct {
	ID          string   `json:"id"`
	Model       string   `json:"model"`
	Temperature *float64 `json:"temperature,omitempty"`
	Effort      string   `json:"effort,omitempty"`
	Notes       string   `json:"notes"`
}

func allArms() []Arm {
	zero := 0.0
	return []Arm{
		{
			ID: "haiku45-t0", Model: "anthropic/claude-haiku-4.5", Temperature: &zero,
			Notes: "today's production: Haiku 4.5 pinned to temperature 0",
		},
		{
			ID: "haiku45", Model: "anthropic/claude-haiku-4.5",
			Notes: "Haiku 4.5 at the provider default temperature; isolates the sampling effect",
		},
		{
			ID: "haiku55", Model: "anthropic/claude-haiku-5.5",
			Notes: "Haiku 5.5 with provider defaults (adaptive thinking, medium effort)",
		},
		{
			ID: "haiku55-low", Model: "anthropic/claude-haiku-5.5", Effort: "low",
			Notes: "Haiku 5.5 with reasoning_effort low",
		},
	}
}

func selectArms(ids string) ([]Arm, error) {
	all := allArms()
	if ids == "" {
		return all, nil
	}
	var out []Arm
	for id := range strings.SplitSeq(ids, ",") {
		id = strings.TrimSpace(id)
		i := slices.IndexFunc(all, func(a Arm) bool { return a.ID == id })
		if i < 0 {
			return nil, fmt.Errorf("unknown arm %q", id)
		}
		// One arm twice would make two jobs with one run id.
		if slices.ContainsFunc(out, func(a Arm) bool { return a.ID == id }) {
			return nil, fmt.Errorf("arm %q is in -arms twice", id)
		}
		out = append(out, all[i])
	}
	return out, nil
}

// prices is USD per million tokens, input then output, as OpenRouter listed
// the Anthropic ids on 2026-10-08. Cost is derived from the row's recorded
// usage at the arm's model id, never estimated from text length.
var prices = map[string][2]float64{
	"anthropic/claude-haiku-4.5": {1.00, 5.00},
	"anthropic/claude-haiku-5.5": {0.10, 0.50},
}

func costUSD(model string, promptTokens, completionTokens int) float64 {
	p, ok := prices[model]
	if !ok {
		return 0
	}
	return (float64(promptTokens)*p[0] + float64(completionTokens)*p[1]) / 1e6
}

// Row is one scored (case, arm, rep) result. Grade is nil for the
// ambiguous bucket. Token counts sum every HTTP call made for the row,
// transient and contract retries included; latency is the final call alone.
type Row struct {
	ID               string             `json:"id"`
	Bucket           string             `json:"bucket"`
	Split            string             `json:"split"`
	Label            string             `json:"label"`
	Variant          string             `json:"variant"`
	Rep              int                `json:"rep"`
	Verdict          string             `json:"verdict"`
	Confidence       float64            `json:"confidence"`
	Signals          int                `json:"signals"`
	Summary          string             `json:"summary"`
	Grade            map[string]float64 `json:"grade,omitempty"`
	Model            string             `json:"model"`
	PromptTokens     int                `json:"prompt_tokens"`
	CompletionTokens int                `json:"completion_tokens"`
	ReasoningTokens  int                `json:"reasoning_tokens"`
	CostUSD          float64            `json:"cost_usd"`
	LatencyMS        int64              `json:"latency_ms"`
	Attempts         int                `json:"attempts"`
	Trace            string             `json:"trace"`
}

// ErrRow is an attempt that produced no scorable output. It lives in
// errors.jsonl so plumbing failures never land in the score.
type ErrRow struct {
	ID       string `json:"id"`
	Variant  string `json:"variant"`
	Rep      int    `json:"rep"`
	Class    string `json:"class"`
	Error    string `json:"error"`
	Attempts int    `json:"attempts"`
	Trace    string `json:"trace"`
	// Rounds is how many rounds the job has finished, the one that gave
	// this row the last (jobs.go). A run from before rounds leaves it out.
	Rounds int `json:"rounds,omitempty"`
}

type job struct {
	c   Case
	arm Arm
	rep int // counts from 0, as the row and trace names do
	// round is the round a call asks; ask sets it on its copy of the job,
	// so the log line and the trace name it.
	round int
}

// recordingBackend keeps every raw model reply for the trace, including the
// confidence_basis the judge parser drops.
type recordingBackend struct {
	llm.Backend
	raws []string
}

func (r *recordingBackend) Complete(ctx context.Context, system, user string) (string, error) {
	out, err := r.Backend.Complete(ctx, system, user)
	if err == nil {
		r.raws = append(r.raws, out)
	}
	return out, err
}

type trace struct {
	Case    string         `json:"case"`
	Variant string         `json:"variant"`
	Rep     int            `json:"rep"`
	Arm     Arm            `json:"arm"`
	Text    string         `json:"text"`
	Replies []string       `json:"replies"`
	Calls   []llm.CallInfo `json:"calls"`
	Verdict *judge.Verdict `json:"verdict,omitempty"`
	Error   string         `json:"error,omitempty"`
}

// outcome is what one job's paid call came back with.
type outcome struct {
	verdict *judge.Verdict
	replies []string       // every raw model reply, for the trace
	calls   []llm.CallInfo // every exchange the backend reported
	err     error          // the last attempt's
}

// backendFor builds the backend one job calls: the run's backend on the
// arm's model and request knobs, reporting every exchange to observe.
func (b *batch) backendFor(arm Arm, observe func(llm.CallInfo)) (llm.Backend, error) {
	return b.selectBackend(llm.Options{
		Backend: judgeBackend, Model: arm.Model, Effort: arm.Effort,
		Temperature: arm.Temperature, Observe: observe,
	})
}

// errBackend marks a job whose backend could not be built, so it made no
// call.
var errBackend = errors.New("build backend")

// call judges j's case once on its arm through the production path,
// retrying transient provider failures with jittered backoff. judge.Run's
// own contract retry stays in: the observer counts every HTTP call.
func (b *batch) call(ctx context.Context, j job) outcome {
	var o outcome
	be, err := b.backendFor(j.arm, func(ci llm.CallInfo) { o.calls = append(o.calls, ci) })
	if err != nil {
		o.err = fmt.Errorf("%w: %w", errBackend, err)
		return o
	}
	rec := &recordingBackend{Backend: be}
	for attempt := 1; ; attempt++ {
		cctx, cancel := context.WithTimeout(ctx, callTimeout)
		o.verdict, o.err = judge.Run(cctx, rec, j.c.Text)
		cancel()
		o.replies = rec.raws
		if o.err == nil || ctx.Err() != nil || !transient(o.err, o.calls) ||
			attempt == maxAttempts {
			return o
		}
		time.Sleep(time.Duration(attempt*attempt)*time.Second + rand.N(time.Second))
	}
}

// cutShort reports whether the end of ctx cut a call short, leaving
// nothing to save: the call failed after ctx ended, with the context's
// error or with no response. An HTTP status is a response, so a 4xx is
// saved. The claude CLI, killed by the context, reports an exit with
// status 1 and an error that does not wrap the context's, so a status
// under 100 counts as no response. The csl ask eval decides the same way.
func cutShort(ctx context.Context, err error, calls []llm.CallInfo) bool {
	if err == nil || ctx.Err() == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return len(calls) == 0 || calls[len(calls)-1].Status < 100
}

// record writes the trace of j's call and returns what the round saves:
// the call, or an error row for a call that failed or was served by
// another model.
func (b *batch) record(j job, o outcome) jobResult {
	path := writeTrace(b.traceDir, j, o)
	erow := func(class, msg string) jobResult {
		return jobResult{Err: &ErrRow{
			ID: j.c.ID, Variant: j.arm.ID, Rep: j.rep,
			Class: class, Error: msg, Attempts: len(o.calls), Trace: path,
		}}
	}
	if o.err != nil {
		return erow(classify(o.err, o.calls), o.err.Error())
	}
	last := o.calls[len(o.calls)-1]
	if !servedMatches(j.arm.Model, last.Model) {
		return erow(
			"served-model-mismatch",
			fmt.Sprintf("asked %q, served %q", j.arm.Model, last.Model),
		)
	}
	c := callRecord{
		Answer: *o.verdict, Model: last.Model, LatencyMS: last.Latency.Milliseconds(),
		Attempts: len(o.calls), Trace: path,
	}
	for _, ci := range o.calls {
		c.PromptTokens += ci.PromptTokens
		c.CompletionTokens += ci.CompletionTokens
		c.ReasoningTokens += ci.ReasoningTokens
	}
	return jobResult{Call: &c}
}

// row builds the scored row of c, the call j made, with j's case as it is
// now: its label, bucket and split, the grade against that label, and the
// price of the recorded usage.
func (j job) row(c callRecord) Row {
	return Row{
		ID: j.c.ID, Bucket: j.c.Bucket, Split: j.c.Split, Label: j.c.Label,
		Variant: j.arm.ID, Rep: j.rep, Verdict: c.Answer.Verdict,
		Confidence: c.Answer.Confidence, Signals: len(c.Answer.Signals), Summary: c.Answer.Summary,
		Grade: grade(j.c, c.Answer.Verdict), Model: c.Model,
		PromptTokens: c.PromptTokens, CompletionTokens: c.CompletionTokens,
		ReasoningTokens: c.ReasoningTokens,
		CostUSD:         costUSD(j.arm.Model, c.PromptTokens, c.CompletionTokens),
		LatencyMS:       c.LatencyMS, Attempts: c.Attempts, Trace: c.Trace,
	}
}

// transient reports whether the failure is worth another attempt: a rate
// limit or server error on the last call, or no response at all.
func transient(err error, calls []llm.CallInfo) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if len(calls) == 0 {
		return true
	}
	status := calls[len(calls)-1].Status
	return status == http.StatusTooManyRequests || status >= 500
}

func classify(err error, calls []llm.CallInfo) string {
	msg := err.Error()
	switch {
	case errors.Is(err, errBackend):
		return "harness"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case strings.Contains(msg, "JSON contract"):
		return "contract"
	case strings.Contains(msg, "no content"):
		return "empty"
	case len(calls) == 0:
		return "network"
	}
	status := calls[len(calls)-1].Status
	switch {
	case status == http.StatusTooManyRequests || status >= 500:
		return "transient-exhausted"
	case status >= 400:
		return fmt.Sprintf("http-%d", status)
	}
	return "other"
}

// servedMatches accepts the exact id or a provider suffix on it (OpenRouter
// may report a routing variant); anything else is a substitution.
func servedMatches(asked, served string) bool {
	return served == asked || strings.HasPrefix(served, asked+":")
}

func writeTrace(dir string, j job, o outcome) string {
	t := trace{
		Case: j.c.ID, Variant: j.arm.ID, Rep: j.rep, Arm: j.arm, Text: j.c.Text,
		Replies: o.replies, Calls: o.calls, Verdict: o.verdict,
	}
	if o.err != nil {
		t.Error = o.err.Error()
	}
	// Each round keeps its own trace; round 1 keeps the name from before rounds.
	name := fmt.Sprintf("%s__%s__rep%d", j.arm.ID, j.c.ID, j.rep)
	if j.round > 1 {
		name += fmt.Sprintf("__round%d", j.round)
	}
	path := filepath.Join(dir, name+".json")
	data, merr := json.MarshalIndent(t, "", "  ")
	if merr == nil {
		merr = os.WriteFile(path, data, 0o644)
	}
	if merr != nil {
		fmt.Fprintf(os.Stderr, "trace %s: %v\n", path, merr)
	}
	return path
}
