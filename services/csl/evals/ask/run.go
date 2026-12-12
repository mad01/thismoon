package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mad01/thismoon/kit/llm"
	"github.com/mad01/thismoon/kit/progstatus"
	"github.com/mad01/thismoon/services/csl/internal/ask"
)

const (
	// maxAttempts bounds the retries on a transient provider failure.
	maxAttempts = 3
	// callTimeout bounds one attempt. A 2000-line corpus is about 30k
	// tokens in, and a slow provider route can take a minute on it.
	callTimeout = 180 * time.Second
	// maxWorkers caps -workers. The eval runs on a laptop, and each worker
	// holds a network call open and makes synced saves to the state store.
	maxWorkers = 8
)

// Arm is one worker model at one effort. Every arm gets the same prompt and
// message through the run's backend (kit/llm); Model is the canonical
// Anthropic id and the backend translates it.
type Arm struct {
	ID     string `json:"id"`
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"`
	Notes  string `json:"notes"`
}

func allArms() []Arm {
	return []Arm{
		{
			ID: "haiku55", Model: "claude-haiku-5-5",
			Notes: "the candidate worker: Haiku 5.5 at the default effort",
		},
		{
			ID: "haiku55-low", Model: "claude-haiku-5-5", Effort: "low",
			Notes: "Haiku 5.5 at low effort: the cheapest and fastest shape",
		},
		{
			ID: "haiku55-medium", Model: "claude-haiku-5-5", Effort: "medium",
			Notes: "Haiku 5.5 at medium effort, the API default, named so a sweep can pin it",
		},
		{
			ID: "haiku55-high", Model: "claude-haiku-5-5", Effort: "high",
			Notes: "Haiku 5.5 at high effort: more thinking on a task the facts already pass",
		},
		{
			ID: "haiku55-xhigh", Model: "claude-haiku-5-5", Effort: "xhigh",
			Notes: "Haiku 5.5 at xhigh effort, between high and max",
		},
		{
			ID: "haiku55-max", Model: "claude-haiku-5-5", Effort: "max",
			Notes: "Haiku 5.5 at max effort: the top of the sweep",
		},
		{
			ID: "sonnet55", Model: "claude-sonnet-5-5",
			Notes: "the ceiling: Sonnet 5.5 at the default effort, to show what Haiku leaves on the table",
		},
		{
			ID: "opus55-low", Model: "claude-opus-5-5", Effort: "low",
			Notes: "Opus 5.5 at low effort: the strongest reader with the thinking turned down",
		},
		{
			ID: "opus55", Model: "claude-opus-5-5",
			Notes: "Opus 5.5 at the default effort: the strongest reader as a session runs it",
		},
		{
			ID: "fable51", Model: "claude-fable-5-1",
			Notes: "Fable 5.1 at the default effort: the session model reading the corpus on its own",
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

// Row is one scored (case, arm, rep) result.
type Row struct {
	ID               string  `json:"id"`
	Split            string  `json:"split"`
	Variant          string  `json:"variant"`
	Via              string  `json:"via"`
	Rep              int     `json:"rep"`
	Answer           string  `json:"answer"`
	Grade            Grade   `json:"grade"`
	CorpusFiles      int     `json:"corpus_files"`
	CorpusLines      int     `json:"corpus_lines"`
	CorpusChars      int     `json:"corpus_chars"`
	Model            string  `json:"model"`
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	ReasoningTokens  int     `json:"reasoning_tokens"`
	CostUSD          float64 `json:"cost_usd"`
	LatencyMS        int64   `json:"latency_ms"`
	Attempts         int     `json:"attempts"`
	Trace            string  `json:"trace"`
}

// ErrRow is an attempt that produced no answer. It lives in errors.jsonl so
// plumbing failures never land in the score.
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
	c      Case
	corpus Corpus
	arm    Arm
	rep    int
	// round is the round a call asks; ask sets it on its copy of the job,
	// so the log line and the trace name it.
	round int
}

type trace struct {
	Case     string         `json:"case"`
	Variant  string         `json:"variant"`
	Rep      int            `json:"rep"`
	Arm      Arm            `json:"arm"`
	Question string         `json:"question"`
	Corpus   Corpus         `json:"corpus"`
	Reply    string         `json:"reply"`
	Calls    []llm.CallInfo `json:"calls"`
	Grade    *Grade         `json:"grade,omitempty"`
	Error    string         `json:"error,omitempty"`
}

// runMeta is run.json: what the run asked for, and each case's corpus as
// it was resolved, so a later reader knows what the worker saw.
type runMeta struct {
	// Started is when the first invocation on the run directory started,
	// and Resumed, set on a resume, when the latest one did.
	Started    time.Time  `json:"started"`
	Resumed    *time.Time `json:"resumed,omitempty"`
	Finished   time.Time  `json:"finished"`
	Via        string     `json:"via"`
	Arms       []Arm      `json:"arms"`
	Reps       int        `json:"reps"`
	Split      string     `json:"split"`
	Filter     string     `json:"filter,omitempty"`
	PromptHash string     `json:"prompt_hash"`
	// Regraded is set when -regrade rescored the answers with edited
	// cases; the answers and traces are the original run's.
	Regraded *time.Time `json:"regraded,omitempty"`
	Cases    []caseMeta `json:"cases"`
}

type caseMeta struct {
	ID     string `json:"id"`
	Split  string `json:"split"`
	Budget int    `json:"budget"`
	Corpus Corpus `json:"corpus"`
}

type runOptions struct {
	casesDir  string
	armIDs    string
	via       string
	reps      int
	outDir    string
	workers   int
	maxRounds int
	filter    string
	split     string
	list      bool
	oracle    bool
	report    string
	regrade   string

	// selectBackend builds a backend from kit/llm options; nil is
	// llm.Select. Tests put a fake here, so no test calls a provider.
	selectBackend func(llm.Options) (llm.Backend, error)
}

func run(opts runOptions, status *progstatus.Reporter) error {
	if opts.report != "" {
		return rerender(opts.report)
	}
	if opts.regrade != "" {
		return regrade(opts.regrade, opts.casesDir)
	}
	ctx, stop := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
		syscall.SIGHUP,
	)
	defer stop()

	all, err := loadCases(opts.casesDir)
	if err != nil {
		return err
	}
	cases, err := selectCases(all, opts.filter, opts.split)
	if err != nil {
		return err
	}
	status.Working("resolving corpora")
	corpora := map[string]Corpus{}
	for _, c := range cases {
		corpus, err := resolveCorpus(ctx, c)
		if err != nil {
			return err
		}
		corpora[c.ID] = corpus
	}
	if opts.list {
		return writeList(os.Stdout, cases, corpora)
	}
	if opts.oracle {
		return runGates(os.Stdout, cases, corpora)
	}
	return runBatch(ctx, opts, cases, corpora, status)
}

// runBatch asks every (arm, case, rep) job of the selection and writes the
// run directory. The jobs are a kit/evalbatch batch (jobs.go), so a rerun
// into the same -out asks only the jobs that have not finished, and gives
// each job that ended in an error row a new round, up to -max-rounds. One
// process at a time works in a run directory: open locks it until the
// batch closes.
func runBatch(
	ctx context.Context,
	opts runOptions,
	cases []Case,
	corpora map[string]Corpus,
	status *progstatus.Reporter,
) (err error) {
	b, err := newBatch(opts, cases, corpora)
	if err != nil {
		return err
	}
	bt, err := b.open(opts.workers, opts.maxRounds)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, bt.Close()) }()
	meta := runMeta{
		Started: bt.Started(), Via: b.via, Arms: b.arms, Reps: opts.reps, Split: opts.split,
		Filter: opts.filter, PromptHash: promptHash(), Cases: caseMetas(cases, corpora),
	}
	if bt.Resumed() {
		fmt.Fprintf(os.Stderr, "resuming %s: %s\n", b.dir, bt.Counts())
		meta.Resumed = &b.started
	}
	status.Working(fmt.Sprintf("%d jobs on %d arms via %s", len(b.jobs), len(b.arms), b.via))
	driveErr := bt.Drive(ctx)
	res, err := b.collect(bt)
	if err != nil {
		return errors.Join(driveErr, err)
	}
	meta.Finished = time.Now()
	if err := writeRun(b.dir, meta, res); err != nil {
		return err
	}
	fmt.Println(b.dir)
	if driveErr != nil {
		return driveErr
	}
	if res.pending > 0 {
		status.Idle()
		return fmt.Errorf(
			"interrupted with %d of %d jobs done; the same command with -out %s resumes it "+
				"and retries each job that ended in an error, up to %d rounds (-max-rounds)",
			len(b.jobs)-res.pending, len(b.jobs), b.dir, opts.maxRounds,
		)
	}
	status.Done(fmt.Sprintf("%d rows, %d errors", len(res.rows), len(res.errs)))
	return nil
}

// newBatch checks the flags a batch reads and builds the batch of the
// selection: its arms, backend, run directory and every (arm, case, rep)
// job. It makes the run directory and its traces/.
func newBatch(opts runOptions, cases []Case, corpora map[string]Corpus) (*batch, error) {
	arms, err := selectArms(opts.armIDs)
	if err != nil {
		return nil, err
	}
	if err := checkBatchFlags(opts); err != nil {
		return nil, err
	}
	selectBackend := opts.selectBackend
	if selectBackend == nil {
		selectBackend = llm.Select
	}
	via, err := resolveVia(selectBackend, opts.via)
	if err != nil {
		return nil, err
	}
	b := &batch{
		via: via, dir: opts.outDir, arms: arms, selectBackend: selectBackend, started: time.Now(),
	}
	if b.dir == "" {
		b.dir = filepath.Join(
			filepath.Dir(opts.casesDir),
			"runs",
			b.started.Format("20060102-150405"),
		)
	}
	b.traceDir = filepath.Join(b.dir, "traces")
	if err := os.MkdirAll(b.traceDir, 0o755); err != nil {
		return nil, err
	}
	for _, arm := range arms {
		for _, c := range cases {
			for rep := 1; rep <= opts.reps; rep++ {
				b.jobs = append(b.jobs, job{c: c, corpus: corpora[c.ID], arm: arm, rep: rep})
			}
		}
	}
	return b, nil
}

// checkBatchFlags checks the numeric flags a batch reads.
func checkBatchFlags(opts runOptions) error {
	if opts.reps < 1 {
		return errors.New("-reps must be at least 1")
	}
	if opts.workers < 1 || opts.workers > maxWorkers {
		return fmt.Errorf("-workers is %d, it must be 1 to %d", opts.workers, maxWorkers)
	}
	if opts.maxRounds < 1 {
		return errors.New("-max-rounds must be at least 1")
	}
	return nil
}

// caseMetas is run.json's record of each case and its resolved corpus.
func caseMetas(cases []Case, corpora map[string]Corpus) []caseMeta {
	out := make([]caseMeta, 0, len(cases))
	for _, c := range cases {
		out = append(out, caseMeta{
			ID: c.ID, Split: c.Split, Budget: c.MaxAnswerChars, Corpus: corpora[c.ID],
		})
	}
	return out
}

// writeRun writes the run directory's rows, error rows, run.json and
// summary.md.
func writeRun(dir string, meta runMeta, res batchResults) error {
	if err := writeJSONL(filepath.Join(dir, "results.jsonl"), res.rows); err != nil {
		return err
	}
	if err := writeJSONL(filepath.Join(dir, "errors.jsonl"), res.errs); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(dir, "run.json"), meta); err != nil {
		return err
	}
	return renderSummary(dir, meta, res.rows, res.errs)
}

// resolveVia turns the -via flag into the backend name the run records.
// "auto" is kit/llm's empty selector; the probe here fails early on a
// missing backend instead of once per job.
func resolveVia(selectBackend func(llm.Options) (llm.Backend, error), via string) (string, error) {
	if via == "auto" {
		via = ""
	}
	b, err := selectBackend(llm.Options{Backend: via, AllowCLI: true})
	if err != nil {
		return "", err
	}
	return b.Name(), nil
}

// backendFor builds the backend one job calls: the run's backend on the
// arm's model and effort, reporting every exchange to observe.
func (b *batch) backendFor(arm Arm, observe func(llm.CallInfo)) (llm.Backend, error) {
	return b.selectBackend(llm.Options{
		Backend: b.via, Model: arm.Model, Effort: arm.Effort, AllowCLI: true, Observe: observe,
	})
}

// errBackend marks a job whose backend could not be built, so it made no
// call.
var errBackend = errors.New("build backend")

// call makes j's paid call: it asks the case once on the arm, retrying a
// transient provider failure with jittered backoff. It returns the reply,
// every exchange the backend reported, and the last attempt's error.
func (b *batch) call(ctx context.Context, j job) (string, []llm.CallInfo, error) {
	var calls []llm.CallInfo
	be, err := b.backendFor(j.arm, func(ci llm.CallInfo) { calls = append(calls, ci) })
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", errBackend, err)
	}
	message := buildMessage(j.corpus, j.c.Question)
	for attempt := 1; ; attempt++ {
		cctx, cancel := context.WithTimeout(ctx, callTimeout)
		reply, err := be.Complete(cctx, ask.SystemPrompt, message)
		cancel()
		var info llm.CallInfo
		if len(calls) >= attempt {
			info = calls[len(calls)-1]
		}
		if err == nil || ctx.Err() != nil || !transient(err, info) || attempt == maxAttempts {
			return reply, calls, err
		}
		time.Sleep(time.Duration(attempt*attempt)*time.Second + rand.N(time.Second))
	}
}

// cutShort reports whether the end of ctx cut a call short, leaving
// nothing to save: the call failed after ctx ended, with the context's
// error or with no response. An HTTP status is a response, so a 4xx is
// saved. The claude CLI, killed by the context, reports an exit with
// status 1 and an error that does not wrap the context's, so a status
// under 100 counts as no response.
func cutShort(ctx context.Context, err error, calls []llm.CallInfo) bool {
	if err == nil || ctx.Err() == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return len(calls) == 0 || calls[len(calls)-1].Status < 100
}

// record writes the trace of j's call and returns what the step saves:
// the call, or an error row for a call that failed or was served by
// another model.
func (b *batch) record(j job, reply string, calls []llm.CallInfo, err error) jobResult {
	var g *Grade
	if err == nil {
		gg := grade(j.c, j.corpus, reply)
		g = &gg
	}
	path := writeTrace(b.traceDir, j, reply, calls, g, err)
	erow := func(class, msg string) jobResult {
		return jobResult{Err: &ErrRow{
			ID: j.c.ID, Variant: j.arm.ID, Rep: j.rep,
			Class: class, Error: msg, Attempts: len(calls), Trace: path,
		}}
	}
	if err != nil {
		return erow(classify(err, calls), err.Error())
	}
	last := calls[len(calls)-1]
	if !servedMatches(j.arm.Model, last.Model) {
		return erow(
			"served-model-mismatch",
			fmt.Sprintf("asked %q, served %q", j.arm.Model, last.Model),
		)
	}
	c := callRecord{
		Answer: reply, Model: last.Model, LatencyMS: last.Latency.Milliseconds(),
		Attempts: len(calls), Trace: path,
	}
	for _, ci := range calls {
		c.PromptTokens += ci.PromptTokens
		c.CompletionTokens += ci.CompletionTokens
		c.ReasoningTokens += ci.ReasoningTokens
	}
	return jobResult{Call: &c}
}

// row grades c, the call j made, with j's case as it is now, and prices it.
func (b *batch) row(j job, c callRecord) Row {
	return Row{
		ID: j.c.ID, Split: j.c.Split, Variant: j.arm.ID, Via: b.via, Rep: j.rep,
		Answer: c.Answer, Grade: grade(j.c, j.corpus, c.Answer),
		CorpusFiles: len(
			j.corpus.Files,
		), CorpusLines: j.corpus.Lines(), CorpusChars: j.corpus.Bytes(),
		Model: c.Model, PromptTokens: c.PromptTokens, CompletionTokens: c.CompletionTokens,
		ReasoningTokens: c.ReasoningTokens,
		CostUSD:         ask.CostUSD(j.arm.Model, c.PromptTokens, c.CompletionTokens),
		LatencyMS:       c.LatencyMS, Attempts: c.Attempts, Trace: c.Trace,
	}
}

// transient reports whether the failure is worth another attempt: a rate
// limit or server error, a timeout, or no response at all (a zero info).
func transient(err error, info llm.CallInfo) bool {
	if errors.Is(err, context.DeadlineExceeded) || info.Status == 0 {
		return true
	}
	return info.Status == http.StatusTooManyRequests || info.Status >= 500
}

func classify(err error, calls []llm.CallInfo) string {
	msg := err.Error()
	switch {
	case errors.Is(err, errBackend):
		return "backend"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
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

// servedMatches accepts the model the arm asked for under any id a
// backend reports it as: the canonical id, OpenRouter's dotted id with
// an optional routing suffix, a dated snapshot of the canonical id, or
// the canonical id with a context marker ("[1m]"), which the claude CLI
// reports for the long-context models. Anything else is a substitution.
func servedMatches(asked, served string) bool {
	if served == asked || strings.HasPrefix(served, asked+"-") ||
		strings.HasPrefix(served, asked+"[") {
		return true
	}
	if or := llm.OpenRouterID(asked); or != asked {
		return served == or || strings.HasPrefix(served, or+":")
	}
	return false
}

func writeTrace(dir string, j job, reply string, calls []llm.CallInfo, g *Grade, err error) string {
	t := trace{
		Case: j.c.ID, Variant: j.arm.ID, Rep: j.rep, Arm: j.arm,
		Question: j.c.Question, Corpus: j.corpus, Reply: reply, Calls: calls, Grade: g,
	}
	if err != nil {
		t.Error = err.Error()
	}
	// Each round keeps its own trace; round 1 keeps the name from before rounds.
	name := fmt.Sprintf("%s__%s__rep%d", j.arm.ID, j.c.ID, j.rep)
	if j.round > 1 {
		name += fmt.Sprintf("__round%d", j.round)
	}
	path := filepath.Join(dir, name+".json")
	if werr := writeJSON(path, t); werr != nil {
		fmt.Fprintf(os.Stderr, "trace %s: %v\n", path, werr)
	}
	return path
}

func passWord(pass bool) string {
	if pass {
		return "pass"
	}
	return "FAIL"
}

// runGates checks the grader against each case before anything is paid
// for: the oracle must score full marks, an empty answer none, and the
// corpus echoed back must fail the budget.
func runGates(w *os.File, cases []Case, corpora map[string]Corpus) error {
	failed := 0
	for _, c := range cases {
		corpus := corpora[c.ID]
		for _, gate := range []struct {
			name   string
			answer string
			ok     func(Grade) bool
		}{
			{"oracle", c.Oracle, func(g Grade) bool { return g.Pass && g.LineClaimsWrong == 0 }},
			{"empty", "", func(g Grade) bool { return g.Found == 0 && !g.Pass }},
			{"dump", corpus.dump(), func(g Grade) bool { return !g.Pass && !g.BudgetOK }},
		} {
			g := grade(c, corpus, gate.answer)
			if gate.ok(g) {
				fmt.Fprintf(
					w,
					"  pass  %-8s %-32s %d/%d facts, %d/%d chars, line claims %d wrong of %d\n",
					gate.name,
					c.ID,
					g.Found,
					g.Total,
					g.Chars,
					g.Budget,
					g.LineClaimsWrong,
					g.LineClaims,
				)
				continue
			}
			failed++
			fmt.Fprintf(
				w,
				"  FAIL  %-8s %-32s %d/%d facts, %d/%d chars, line claims %d wrong of %d\n",
				gate.name,
				c.ID,
				g.Found,
				g.Total,
				g.Chars,
				g.Budget,
				g.LineClaimsWrong,
				g.LineClaims,
			)
			if len(g.Missing) > 0 {
				fmt.Fprintf(w, "        missing: %s\n", strings.Join(g.Missing, " | "))
			}
			if len(g.Forbidden) > 0 {
				fmt.Fprintf(w, "        forbidden: %s\n", strings.Join(g.Forbidden, " | "))
			}
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d gate checks failed", failed)
	}
	return nil
}

// writeList prints the sign-off document: each case with the corpus its
// query resolved to, the question, the facts, and the oracle.
func writeList(w *os.File, cases []Case, corpora map[string]Corpus) error {
	train, test := 0, 0
	for _, c := range cases {
		if c.Split == splitTest {
			test++
		} else {
			train++
		}
	}
	fmt.Fprintf(
		w,
		"# csl ask eval: %d cases (%d train, %d test), prompt %s\n",
		len(cases),
		train,
		test,
		promptHash(),
	)
	for _, c := range cases {
		corpus := corpora[c.ID]
		fmt.Fprintf(w, "\n## %s (%s): %s\n\n", c.ID, c.Split, c.Title)
		if c.Query != "" {
			fmt.Fprintf(w, "Query: `%s`", c.Query)
			if c.File != "" {
				fmt.Fprintf(w, " with file `%s`", c.File)
			}
			fmt.Fprintf(w, ", %d of %d matched files kept\n", len(corpus.Files), corpus.Matched)
		} else {
			fmt.Fprintf(w, "Files: given explicitly\n")
		}
		fmt.Fprintf(
			w,
			"Corpus: %d lines, %d bytes, about %dk tokens\n",
			corpus.Lines(),
			corpus.Bytes(),
			corpus.Bytes()/4000,
		)
		for _, f := range corpus.Files {
			fmt.Fprintf(w, "- %s (%d lines)\n", f.Path, f.Lines)
		}
		fmt.Fprintf(w, "\nQuestion: %s\n", c.Question)
		fmt.Fprintf(w, "Budget: %d chars\n", c.MaxAnswerChars)
		fmt.Fprintln(w, "Expected:")
		for _, e := range c.Expected {
			fmt.Fprintf(w, "- `%s`\n", e)
		}
		if len(c.Forbidden) > 0 {
			fmt.Fprintln(w, "Forbidden:")
			for _, f := range c.Forbidden {
				fmt.Fprintf(w, "- `%s`\n", f)
			}
		}
		fmt.Fprintf(w, "Oracle:\n%s", indent(c.Oracle))
		if c.Notes != "" {
			fmt.Fprintf(w, "Notes: %s\n", strings.TrimSpace(c.Notes))
		}
	}
	return nil
}

func indent(s string) string {
	var b strings.Builder
	for line := range strings.SplitSeq(strings.TrimRight(s, "\n"), "\n") {
		b.WriteString("    " + line + "\n")
	}
	return b.String()
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func writeJSONL[T any](path string, rows []T) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return f.Close()
}

func readJSONL[T any](path string) ([]T, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []T
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var v T
		if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, v)
	}
	return out, sc.Err()
}

// regrade rescores an existing run's answers with the cases as they are
// now, so a pattern or budget edit can be judged without paying for the
// answers again. The corpus is re-read from the paths run.json recorded,
// and a file whose size changed since the run is reported.
func regrade(dir, casesDir string) error {
	cases, err := loadCases(casesDir)
	if err != nil {
		return err
	}
	byID := map[string]Case{}
	for _, c := range cases {
		byID[c.ID] = c
	}
	data, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err != nil {
		return err
	}
	var meta runMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return err
	}
	corpora := map[string]Corpus{}
	for i, cm := range meta.Cases {
		c, ok := byID[cm.ID]
		if !ok {
			return fmt.Errorf("case %s is in the run but not under %s", cm.ID, casesDir)
		}
		corpus := Corpus{
			Repo: cm.Corpus.Repo, Root: cm.Corpus.Root, Query: cm.Corpus.Query, Matched: cm.Corpus.Matched,
		}
		for _, f := range cm.Corpus.Files {
			cf, err := readCorpusFile(cm.Corpus.Root, f.Path)
			if err != nil {
				return fmt.Errorf("%s: %w", cm.ID, err)
			}
			if cf.Bytes != f.Bytes {
				fmt.Fprintf(os.Stderr, "%s: %s is %d bytes now, was %d at run time\n",
					cm.ID, f.Path, cf.Bytes, f.Bytes)
			}
			corpus.Files = append(corpus.Files, cf)
		}
		corpora[cm.ID] = corpus
		meta.Cases[i].Budget = c.MaxAnswerChars
	}
	rows, err := readJSONL[Row](filepath.Join(dir, "results.jsonl"))
	if err != nil {
		return err
	}
	errs, err := readJSONL[ErrRow](filepath.Join(dir, "errors.jsonl"))
	if err != nil {
		return err
	}
	armModel := map[string]string{}
	for _, a := range meta.Arms {
		armModel[a.ID] = a.Model
	}
	for i := range rows {
		c, ok := byID[rows[i].ID]
		if !ok {
			return fmt.Errorf("row for case %s has no case file", rows[i].ID)
		}
		rows[i].Grade = grade(c, corpora[rows[i].ID], rows[i].Answer)
		rows[i].CostUSD = ask.CostUSD(
			armModel[rows[i].Variant],
			rows[i].PromptTokens,
			rows[i].CompletionTokens,
		)
	}
	now := time.Now()
	meta.Regraded = &now
	if err := writeJSONL(filepath.Join(dir, "results.jsonl"), rows); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(dir, "run.json"), meta); err != nil {
		return err
	}
	return renderSummary(dir, meta, rows, errs)
}

// rerender rebuilds summary.md for an existing run directory.
func rerender(dir string) error {
	data, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err != nil {
		return err
	}
	var meta runMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return err
	}
	rows, err := readJSONL[Row](filepath.Join(dir, "results.jsonl"))
	if err != nil {
		return err
	}
	errs, err := readJSONL[ErrRow](filepath.Join(dir, "errors.jsonl"))
	if err != nil {
		return err
	}
	return renderSummary(dir, meta, rows, errs)
}
