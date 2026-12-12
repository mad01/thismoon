# Ask eval

A rerunnable measurement of the worker model behind `csl_ask`, the bulk
reader. The bulk reader takes a question over files that a lexical search
selected and has a cheaper model answer it, so the files never enter the
calling agent's context. The question the eval answers is whether that
worker gets the facts right, and at what size and cost. Run it before
picking the worker model, and again when the prompt or the model changes.

## Running it

```
cd services/csl
go run ./evals/ask -list             # the sign-off document, no network
go run ./evals/ask -oracle           # grading gates, no network
go run ./evals/ask -arms haiku55 -reps 1 -filter validmode   # one paid call
go run ./evals/ask -arms haiku55 -reps 3 -split train        # one tuning round
go run ./evals/ask -arms haiku55,sonnet55                    # one matrix, both splits
go run ./evals/ask -via claude -arms opus55-low              # one arm through the claude CLI
go run ./evals/ask -regrade evals/ask/runs/<ts>              # rescore stored answers, no network
go run ./evals/ask -out evals/ask/runs/<ts>                  # resume a run and retry its errors: same flags, same -out
```

`-workers` sets how many calls run at once: 4 by default, at most 8.

Both offline commands still run `csl search` to resolve each case's corpus,
so csl must be on PATH with the repo indexed. The corpus files are read from
the checkout csl indexes, the same place `csl_read` reads them.

A run writes `runs/<timestamp>/`. Inside: `summary.md`, and `results.jsonl`
with one row per case, arm and rep, the answer and its grade included.
`errors.jsonl` holds the attempts that produced no answer. `run.json`
records the arms, the reps, the prompt hash and every case's resolved
corpus. `traces/` keeps every reply with the provider's usage. Git ignores
`runs/`. When a run settles a decision, copy its `summary.md` into
`results/` under a dated name.

## Resuming a run

A job is one case on one arm at one rep, and a round is one try at a job.
The jobs run as a `kit/evalbatch` batch, which keeps each round as a
durable run of `kit/workflow` in the run directory's `state/`. The paid
call is the round's one step. The step saves what the
call returned the moment it lands: the answer, the tokens, the latency, the
served model and the attempts. A call that got a response is saved even
when the stop lands as it returns.

A run that is stopped (Ctrl-C, a kill, a crash) loses only the calls in
flight. On Ctrl-C it still writes the rows it has and says how many jobs
are done. The same command with the same `-out` resumes it and retries the
jobs that ended in an error, up to `-max-rounds`. It reports how many jobs
are done, how many it retries and how many are at the cap. Then it asks
only those left and writes every file again with all the rows.

The grade is not saved. Each time the rows are written, every saved answer
is graded with the cases as they are now, the way `-regrade` grades them.
So a resume keeps what a `-regrade` gave, and the flow "edit a pattern,
regrade, add reps" works on one run directory.

The first run of a job is round 1. A rerun gives each job whose latest
round ended in an error row a new round, one per rerun, until the job has
had `-max-rounds` (3 by default: the first run and two reruns). A job with
a row is never asked again, and a job at the cap keeps its last error row.
A round a stop cut short is the same round on the next rerun, not a new
one. Earlier rounds stay in `state/` and `traces/`. `results.jsonl` and
`errors.jsonl` hold one line per job: the row if a round gave one, else the
last error row, whose `rounds` field counts the rounds the job finished.
With `-max-rounds 1` a rerun retries nothing. `-max-rounds` may change
between reruns.

`batch.json` records what the saved jobs were sent: the prompt hash, the
backend, each case's message (its question and each corpus file, by hash)
and each arm's model and effort. It also keeps when the first invocation
started, which `run.json` reports as `started`; a resume adds `resumed`.

A resume may add jobs, through more `-reps`, another arm, or a wider
`-filter` or `-split`. A pattern, budget or split edit is fine too, since
no call depends on them. A resume refuses any change to what was sent. It
says what changed: a case's question, a corpus file, the files a search
returned, the prompt, the backend, or an arm. It also refuses a selection
that drops a case, an arm or a rep. A saved answer holds only for what it
was sent, so start a new `-out` then. A `batch.json` from before message
hashes resumes while its cases are unchanged. Once a case changes, it
cannot tell the message from the grading, so it refuses.

One process at a time works in a run directory. The first takes a lock on
`batch.lock` in it. A second invocation on the same `-out` fails at once
and names the directory, so it never pays again for the first one's calls
in flight.

## Backends

The calls go through the shared `kit/llm` package, and the runner adds no
transport of its own. `kit/llm` picks the backend in this order unless
`-via` names one. A LiteLLM proxy when `LITELLM_BASE_URL` is set
(`LITELLM_API_KEY` is optional). Then the `claude` CLI when it is on PATH. Then OpenRouter when
`OPENROUTER_API_KEY` is set. OpenRouter is last on purpose: a work machine
has LiteLLM or Claude Enterprise, a personal one has the Claude
subscription, and the metered key is the fallback for both. The runner
reads those variables from its own environment, and the shell does not
source the secrets file. Run `source ~/.config/ralph/secrets.sh` first to
reach LiteLLM or OpenRouter. Without it, auto lands on the claude CLI.

The `claude` backend runs `claude -p` headless, with no tools, hooks or
settings, on whatever account the CLI is signed into. On a subscription its
rows cost nothing extra. The cost column is the list price of the tokens
from the price table on every backend, with no cache discount, so arms
compare fairly whatever order they ran in. The CLI caches the prompt, and
its own cost figure falls for every arm after the first; that figure stays
in the trace. The summary header names the backend a run used. Its
latency includes the CLI's startup, so compare p50 within one backend
only.

Arms name models by their canonical id (`claude-haiku-5-5` and so on) and
`run.go` defines them with their effort. The price table, the worker's
instructions and the message format are csl_ask's own, in
`internal/ask`, so a run measures what the tool sends. `haiku55`
is the candidate worker; `sonnet55`, `opus55-low` and `opus55` are the
ceilings. `fable51` is the session model reading the corpus on its own: the
arm that says whether handing the read to a worker loses anything. No local
model is an arm. The worker is meant to run beside other hosted agents, and
a local model would measure a machine, not the tool.

## Cases

One markdown file per case: YAML frontmatter, then the question.

```
---
id: belt-validmode
title: What validMode accepts
split: train
query: 'sym:validMode'
anchors: [tools/belt/internal/config/config.go]
max_files: 1
max_answer_chars: 700
expected:
  - '\bhard\b'
  - '\b1044\b'
forbidden:
  - '(?i)\bmedium\b'
oracle: |
  - validMode (tools/belt/internal/config/config.go:1044) accepts "", "hard" and "soft".
notes: why it is here and what makes it hard
---
Which mode values does validMode accept, and on which line is it defined?
```

`query` is a zoekt query. The files it matches, in rank order and up to
`max_files`, are the corpus; `file` narrows it with a path regex the way
`--file` does. Lexical search is the driver on purpose: the corpus a case
sees is the corpus `csl_ask` would build from the same query. `files` is an
explicit path list for an ad-hoc run and skips the search. `anchors` are
paths the resolved corpus must include, so a query that drifts fails loudly.

`expected` are regexes the answer must match, one fact each. `forbidden` are
regexes a correct answer never matches: the names and values a worker
invents when it stops reading. `max_answer_chars` is the compression budget,
and an answer over it fails whatever it contains. That is what rejects a
worker that echoes the corpus back. `oracle` is the hand-written ideal
answer. It is the sign-off document and the grading sanity check.

Two rules for new cases. Write every expected fact from the file, with the
line open, never from a worker's answer. And give each case something to
get wrong: a line number, a vocabulary with near-misses, or a function that
does not exist.

## Gates

`-oracle` runs three checks per case before anything is paid for, and
`go test` runs the same three offline from the anchors. The oracle must
pass with no wrong line claim. An empty answer must match no fact. The
corpus echoed back must fail the budget.

## Reading the summary

The arm table carries the headline per arm. Pass needs every expected fact,
no forbidden match, and an answer inside the budget. The mean score is the
share of facts found, which separates a near miss from a blank. The
forbidden and over-budget rates stay in their own columns so a trade
between them is visible. Compression is answer chars over corpus chars, the
share of the files the caller's context pays for. Line claims count the
`path:line` references the worker made and how many name an identifier that
is not on that line. That number is the invented line reference, measured.
Tokens come from the provider's usage block, and cost from the price table
on every backend.

Eight cases at three reps is a small sample, and a difference of one case
between arms is noise. The per-case grid and the misses section are where
the comparison happens. A fact every rep misses is either a worker gap or a
pattern written too tightly, and the trace says which.
