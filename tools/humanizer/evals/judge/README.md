# Judge eval

A rerunnable measurement of the `humanizer judge` pass. Every labeled case
under `cases/` goes through the production `judge.Run` path on each
configured arm, several times over. The run then reports accuracy and
stability per arm, with latency and cost beside them. The rubric and the
model both change over time, and the CLAUDE.md note asks for a spread
re-measure whenever they do. Run this before changing the default model,
the rubric, or the confidence bands.

## Running it

```
cd tools/humanizer
source ~/.secrets.sh                 # exports OPENROUTER_API_KEY
go run ./evals/judge -list           # the sign-off document, no network
go run ./evals/judge -oracle         # grading sanity check, must score 100%
go run ./evals/judge -null likely_ai # grading sanity check, must score the base rate
go run ./evals/judge -arms haiku55 -reps 1 -filter slop   # one paid call
go run ./evals/judge -arms haiku55 -reps 3 -split train   # one tuning round
go run ./evals/judge                 # the full matrix, both splits
go run ./evals/judge -out evals/judge/runs/<ts>   # resume a run: ask the jobs left, retry the errors
```

A paid run reports its status to terminals that implement the Program Status
Protocol (OSC 7501), so an unfocused tab shows when the matrix finishes or
fails. An interrupted run reports idle, which a terminal may drop once the
process exits.

A run writes `runs/<timestamp>/` under the working directory, and its
first line names the directory. Inside: `summary.md`, `results.jsonl`
with one row per case, arm, and rep, and `errors.jsonl` for attempts that
produced no verdict, each with a failure class. `run.json` records the arms,
the reps, and the rubric with its hash. `traces/` keeps every raw model
reply, including the `confidence_basis` the parser drops. These files are
written when the run ends, or when a stop ends it early, from what the
batch saved in `state/` (see Resuming a run). Git ignores
`runs/`. When a run settles a decision, copy its `summary.md` into `results/`
under a dated name so the next run has something to compare against.

All arms go through OpenRouter. `run.go` defines them: Haiku 4.5 pinned to
temperature 0 (the production shape before the judge stopped sending temperature), Haiku 4.5 at the
provider default, Haiku 5.5 at the provider default, and Haiku 5.5 with
`reasoning_effort` low. Add an arm there when a new model or knob needs a
number.

## Resuming a run

A job is one case on one arm at one rep, and a round is one try at a job.
Reps count from 0, as the rows and traces name them. The jobs run as a
`kit/evalbatch` batch, which keeps each round as a durable run of
`kit/workflow` in the run directory's `state/`. The paid call is the
round's one step: `judge.Run` with its contract retry, inside the retries
of a transient provider failure. The step saves what the call returned the
moment it lands: the verdict, the tokens, the latency, the served model and
the attempts. A call that got a response is saved even when the stop lands
as it returns.

A run that is stopped (Ctrl-C, a kill, a crash) loses only the calls in
flight. On Ctrl-C or SIGTERM it still writes the rows it has and says how
many jobs are done. The same command with the same `-out` resumes it and
retries the jobs that ended in an error, up to `-max-rounds`. It reports
how many jobs are done, how many it retries and how many are at the cap.
Then it asks only those left and writes every file again with all the rows.

The grade and the cost are not saved. Each time the rows are written, every
saved verdict is graded against the case labels as they are now, and priced
from the table in `run.go`. A rerun of a finished run asks nothing and
writes the files again, so a label edit or a price change needs no new call.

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

`batch.json` records what the saved jobs were sent: the rubric hash, the
backend, each case's text (by hash) and each arm's model, temperature and
effort. It also keeps when the first invocation started, which `run.json`
reports as `started_at` and in `run_id`; a resume adds `resumed`.

A resume may add jobs, through more `-reps`, another arm, or a wider
`-filter` or `-split`. A label, bucket or split edit is fine too, since no
call depends on them. A resume refuses any change to what was sent. It says
what changed: a case's text, the rubric, the backend, or an arm. It also
refuses a selection that drops a case, an arm or a rep. A saved verdict
holds only for what it was sent, so start a new `-out` then.

One process at a time works in a run directory. The first takes a lock on
`batch.lock` in it. A second invocation on the same `-out` fails at once
and names the directory, so it never pays again for the first one's calls
in flight. `-report` reads only the row files and `run.json`, so it works
on a run directory with or without the batch's files.

## Cases

One markdown file per case, frontmatter then the passage:

```
---
id: human-totem-readme
label: likely_human
bucket: human
source: github.com/mad01/totem README.md, commit abc123 (2018-09-07)
license: owned by the repo author
generator: ""
words: 180
notes: why it is here and what makes it hard
---
The passage, 60 to 350 words.
```

`label` is the expected verdict, `likely_human` or `likely_ai`, or `unknown`
for the ambiguous bucket. `split` is `train` (the default when omitted) or
`test`. `-split test` selects the held-out cases that no rubric change was
tuned on. The summary shows the split beside each case's bucket. The `human` and `ai` buckets carry clean
provenance. Human text was written before LLM assistants existed. AI text
was generated on a recorded date by a recorded model, never the model under
test. Anchors and the known false-positive shapes go in `hard`. The
`ambiguous` bucket holds humanized drafts whose provenance is
AI but whose reading is open; those run and get reported, never graded. The
word count in the frontmatter is informational, since the runner recounts.

Two rules for new cases. Never label a case by what the current judge says
about it, because that trains the eval to reward the incumbent. And never
add a passage that can't live in a public repository.

## Reading the summary

The arm table carries the headline per arm. Accuracy counts `mixed` as a
miss, because the skill treats it as a rewrite target. Recall on AI rows,
specificity on human rows, and the false-positive rate stay in separate
columns so a trade between them stays visible. The stability numbers (flip
rate, agreement, confidence spread) are computed per case across reps,
which is what a paired comparison between arms should read. Latency is the
final HTTP call only. Tokens and cost come from the provider's usage block,
summed over every call the row made, so a contract retry is paid for in the
number.

Twenty scored cases at five reps put the accuracy noise floor near ten
points, and differences inside that band aren't findings. When tuning the
rubric, run rounds on the train split only and read the held-out split once
at the end, on every arm at the full rep count. A rubric that wins on
train and loses on test was fitted to the cases, not to the problem. The per-case grid
is where the real comparison happens. Look for cases whose majority verdict
differs between arms, and for cases whose reps disagree.
