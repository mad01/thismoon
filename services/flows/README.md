# flows

A Go CLI and local web service that runs declared workflows: durable runs
of commands and named waits, started by events or on a schedule. You
declare a workflow in a file under `~/.config/flows/workflows/`. An event
of a kind it names, or the clock, starts a run, and each step runs a
command or waits for a value. Finished steps survive a restart. serve
listens on `http://localhost:7434/`.

flows is a workflow engine to build on, and it reacts to events. Watchers
and tools post events with a kind. A small workflow starts on a kind or a
schedule, does one job, and emits a kind that other workflows start on.
So one workflow can have many producers upstream and many consumers
downstream, and a new reaction is one file, with no code change in flows.
[Pipelines](#pipelines) joins three workflows that way.

## How it works

One process, `flows serve`, owns everything. It loads the config, follows
the events service's feed and advances runs. It also answers a JSON API
and a read-only status page. Every other `flows` command is an HTTP client
of that API, so serve must be running for them.

- Workflows live in config, not code. A workflow is a list of steps. A run
  step starts a command (an argv, no shell), and its stdout is the step's
  result. A wait step waits for a value sent to the run.
- A run has an id, `<workflow>.<key>`. It moves from pending through
  running and waiting to completed, failed or cancelled.
- Events start runs. serve reads the events service's feed with a cursor
  of its own. An event whose kind a workflow lists in `on` starts a run of
  it, with the event as the run's input. The run's key is the event's key,
  or its id when it has none. A `[[wake]]` rule sends an event to a wait
  step of a run, found by one of the event's tags.
- A workflow with `schedule` starts a run on the clock: every so many
  minutes, or once a day. See [A timed job](#a-timed-job).
- A workflow with `emit` sends one event when a run completes, and one
  with `emit_failed` when a step fails for good, so one workflow can start
  another. See [Pipelines](#pipelines).
- A run step with `until` runs in rounds until a field of its result says
  done, and `when` or `unless` skips a step on a field of an earlier
  result or of the input. See [Poll until done](#poll-until-done).
- Steps run at least once. A step that a stop or a crash cut short runs
  again when serve starts. A step whose result is saved never runs again.

The decision behind this shape is `docs/adr/0062` at the repo root.

## Build and run

```bash
make build                     # ./flows
make install                   # build, copy to ~/code/bin/flows, codesign on macOS
flows serve                    # loads ~/.config/flows, listens on 127.0.0.1:7434
flows doctor                   # one line per check
```

The `flows` recipe (`recipes/flows/`) installs the binary and registers
`flows serve` as a t-man agent on port 7434. serve runs outside the
sandbox, and starts each step in a sandbox of its workflow's own, through
`srt-run`. By default a step reads `~/code/bin` and the config directory,
writes only the temp dirs, and reaches every port on loopback but no
other host; a workflow's `grant` adds hosts and paths, and `sandbox =
"off"` runs its steps with all your access
([`config.md`](config.md#sandbox-and-grant-keys)).
[`recipes/flows/CLAUDE.md`](../../recipes/flows/CLAUDE.md) lists what a step
can and cannot do there. Without the recipe, run `flows serve` in a
terminal or under a supervisor of your own, with `srt-run` on its PATH.
serve logs to stderr and stops on Ctrl-C or SIGTERM.

## A first workflow

This walks one run through a workflow that checks a build when an event
says it is done, waits for an approval, then writes a summary. It needs the
events service running on its default port, and `jq`.

1. The check step, a script that reads the state document on stdin and
   prints its result. It lives in the config directory, which every
   sandboxed step may read and run from and no step may write:

   ```sh
   mkdir -p ~/.config/flows/bin
   cat > ~/.config/flows/bin/demo-check <<'EOF'
   #!/bin/sh
   build=$(jq -r .input.key)
   echo "checking $build, try $FLOWS_TRY" >&2
   printf '{"build":"%s","ok":true}\n' "$build"
   EOF
   chmod +x ~/.config/flows/bin/demo-check
   ```

2. The workflow, in `~/.config/flows/workflows/demo.toml`:

   ```toml
   [workflow.demo]
   on    = ["demo.built"]
   limit = { tries = 20, per = "24h" }
   emit  = "demo.reviewed"

   [[workflow.demo.step]]
   name    = "check"
   run     = ["~/.config/flows/bin/demo-check"]
   timeout = "10m"

   [[workflow.demo.step]]
   name = "approve"
   wait = "2d"

   [[workflow.demo.step]]
   name = "summary"
   run  = ["jq", "-c", "{build: .steps.check.build, approval: .steps.approve}"]

   [[workflow.demo.wake]]
   kind = "demo.approved"
   tag  = "build"
   wait = "approve"
   ```

3. Start serve so it loads the workflow: `t-man restart flows` where the
   recipe runs it, else `flows serve` in another terminal. A config error
   stops it with every error listed (`t-man logs flows --stderr`).

4. Send the event that starts a run. Its key becomes the run's key:

   ```bash
   events emit --source demo --title "build 42 done" --kind demo.built --key build-42
   # a prefix also sees a run that starts during the wait; an id must exist already
   flows wait --prefix demo.build-42 --for approve --timeout 1m | jq -r .reason   # waiting
   flows get demo.build-42 | jq .output.steps                           # {"check": {...}}
   ```

5. Approve it with an event whose `build` tag names the run's key, or send
   the value by hand:

   ```bash
   events emit --source demo --title "build 42 approved" --kind demo.approved --tag build=build-42
   # or: flows send demo.build-42 approve '{"by":"me"}'
   flows wait demo.build-42 --timeout 1m | jq -r .run.status            # completed
   events list --kind demo.reviewed                                      # the event the run emitted
   ```

[`config.md`](config.md) has every key, default and load error, the full
step contract, limits and what to do before you change a workflow's steps.

## A timed job

A workflow with `schedule` starts a run on the clock, the way a launchd
job with an interval or a calendar time does. This one runs a script
every 15 minutes.

1. The script. stdout is the step's result, so anything else goes to
   stderr:

   ```sh
   cat > ~/.config/flows/bin/tidy <<'EOF'
   #!/bin/sh
   at=$(jq -r .input.schedule.at)          # the firing this run is for, in UTC
   echo "firing $at, try $FLOWS_TRY" >&2   # stderr: the log, not the result
   printf '{"at":"%s"}\n' "$at"            # stdout: the step's result
   EOF
   chmod +x ~/.config/flows/bin/tidy
   ```

2. The workflow, in `~/.config/flows/workflows/tidy.toml`:

   ```toml
   [workflow.tidy]
   schedule = { every = "15m" }       # or { daily = "07:30" }, in the Mac's zone

   [[workflow.tidy.step]]
   name    = "run"
   run     = ["~/.config/flows/bin/tidy"]
   tries   = 1                         # launchd never tries again; flows tries 3 times by default
   timeout = "10m"                     # the default, 30m, kills a longer job
   ```

3. Restart serve so it loads the workflow (`t-man restart flows`). The
   first look at the clock starts the newest firing, so a run starts at
   once. `flows status` shows the next firing under NEXT.

4. Look at the runs. Each firing starts the run
   `tidy.at-YYYY-MM-DD-HHMMz`, named for its time in UTC:

   ```bash
   flows list --prefix tidy.at-                  # every firing that started
   flows get tidy.at-2026-12-12-0630z | jq .output.steps.run
   flows start tidy test-1                       # one run now, by hand; its input is null
   ```

`every` takes whole minutes, at least `1m`, and fires at the multiples of
the span since 1970-01-01 00:00 UTC, so `15m` fires at :00, :15, :30 and
:45. A restart does not move the grid. `daily` fires once per local date;
a changed time or zone starts its newest firing once, also on a date that
already ran.
[`config.md`](config.md#schedule-keys) has the keys.

### Sleep, downtime and overlap

- **flows never wakes the Mac.** The scheduler looks at the wall clock at
  each firing and at least once a minute. After a wake, or when serve
  starts again, the newest missed firing starts once, within about a
  minute. Older missed firings are dropped: a job that missed four
  firings runs once.
- **One run at a time, by default.** With `overlap = "wait"` a firing
  waits while an earlier scheduled run of the workflow is unfinished,
  also one a limit holds. It starts within a minute of that run's end.
  When the next firing comes first, it takes the waiting one's place, and
  the older one is dropped. `overlap = "start"` starts a run beside the
  one under way, up to `workers` at once.
- **A firing older than `prune_after`** (14 days by default) never
  starts, so a pruned run is not started again.

`flows status`, the status page and `flows doctor` (`schedules-on-time`)
say when a firing waits, was dropped, or did not start.

### Where flows is worse than a launchd job

- **serve must run.** With serve down, no timed job runs. Under the
  recipe a crash restarts it, and it catches up once.
- **One bad workflow file stops every timed job.** serve loads all of the
  config or none of it (`docs/adr/0062`). Run `flows doctor` before a
  restart.
- **A restart kills the steps under way.** `ralph up` with a new binary
  restarts serve; a step cut short runs again from its start.
- **Run files pile up.** Each firing leaves a run file until
  `prune_after` passes. An `every = "1m"` job leaves 1,440 a day and
  20,160 at the default 14 days, and serve reads each one when it starts.
- **No output files of the job's own.** stdout is the step's result, at
  most 64 KiB. stderr goes to the workflow's log in the state directory,
  `logs/<workflow>.log`.
- **One environment for every step.** Steps share serve's PATH and run in
  the home directory. Give a job its own variables with
  `["/usr/bin/env", "K=V", "<command>"]`.
- **The sandbox.** A step runs in its workflow's sandbox: no host off the
  machine and little of `~`, unless the workflow's `grant` names them
  ([`config.md`](config.md#sandbox-and-grant-keys)).
- **Two forms only.** `every` in whole minutes, `1m` at the least, and
  `daily` at one time a day. No weekdays, no several times a day, no cron
  syntax.

It does better on two counts: the grid stays put across a restart, and
each firing is a run with its steps, tries, limits and history.

## Pipelines

Small workflows joined by event kinds make a pipeline. Each starts on a
kind or a schedule, does one job, and emits a kind: `emit` when a run
completes, `emit_failed` when a step fails for good. That kind starts
other workflows, or wakes a run that waits for it. A cancelled run emits
nothing, and neither does a run whose steps changed under it. A run
whose own `emit` fails for good, such as on a refusal from events, ends
failed with no `emit_failed` event, which only a failed step of yours
sends. flows sees only its config, so the first kind comes from a
producer outside it: a watcher, a git hook or an agent that runs
`events emit`.

This pipeline builds each push, tests each build that worked, and
reports on each push once the build and the test have answered:

| Workflow | Starts on | Emits | Starts next |
|---|---|---|---|
| `demo-build` | `demo.push` | `demo.built`, or `demo.build-failed` when it fails | `demo-test`; wakes `demo-report` |
| `demo-test` | `demo.built` | `demo.tested`, or `demo.test-failed` when it fails | wakes `demo-report` |
| `demo-report` | `demo.push` | nothing | nothing |

1. Two steps of your own. Exit 0 is success; anything else fails the try:

   ```sh
   cat > ~/.config/flows/bin/demo-build <<'EOF'
   #!/bin/sh
   echo "$FLOWS_STEP for $FLOWS_RUN" >&2
   echo '{"ok":true}'
   EOF
   cp ~/.config/flows/bin/demo-build ~/.config/flows/bin/demo-test
   chmod +x ~/.config/flows/bin/demo-build ~/.config/flows/bin/demo-test
   ```

2. The three workflows, in `~/.config/flows/workflows/demo-pipeline.toml`:

   ```toml
   [workflow.demo-build]                # build each push
   on          = ["demo.push"]
   emit        = "demo.built"
   emit_failed = "demo.build-failed"

   [[workflow.demo-build.step]]
   name = "build"
   run  = ["~/.config/flows/bin/demo-build"]

   [workflow.demo-test]                 # test each build that worked
   on          = ["demo.built"]
   emit        = "demo.tested"
   emit_failed = "demo.test-failed"

   [[workflow.demo-test.step]]
   name = "test"
   run  = ["~/.config/flows/bin/demo-test"]

   [workflow.demo-report]               # report on each push, once both answered
   on = ["demo.push"]

   [[workflow.demo-report.step]]
   name = "build"
   wait = "1h"

   [[workflow.demo-report.step]]
   name = "test"
   wait = "1h"

   [[workflow.demo-report.step]]
   name = "report"
   run  = ["jq", "-c", "{build: .steps.build.kind, test: (.steps.test.kind // \"no answer\")}"]

   [[workflow.demo-report.wake]]
   kind = "demo.built"
   tag  = "root"
   wait = "build"

   [[workflow.demo-report.wake]]
   kind = "demo.build-failed"
   tag  = "root"
   wait = "build"

   [[workflow.demo-report.wake]]
   kind = "demo.build-failed"           # a failed build runs no test
   tag  = "root"
   wait = "test"

   [[workflow.demo-report.wake]]
   kind = "demo.tested"
   tag  = "root"
   wait = "test"

   [[workflow.demo-report.wake]]
   kind = "demo.test-failed"
   tag  = "root"
   wait = "test"
   ```

3. Restart serve (`t-man restart flows`), then post the push:

   ```bash
   events emit --source demo --title "push 7" --kind demo.push --key push-7
   flows list --prefix demo-        # demo-build.push-7, demo-report.push-7, demo-test.demo-build.push-7
   flows get demo-report.push-7 | jq .output.steps.report     # once it completed
   # {"build":"demo.built","test":"demo.tested"}
   ```

   Make `demo-build` exit 1 and post `push-8`: once its three tries fail,
   it emits `demo.build-failed`, no test runs, and the report shows that
   kind for both. A test that never answers leaves the `test` wait to time
   out after an hour, and the report says `no answer`.

**The fan-in works by `root`.** Every event flows emits carries the tag
`root`: the `tags.root` of the event that started the run, else the run's
own key. The test run is `demo-test.demo-build.push-7`, so its own key is
`demo-build.push-7`, but its root is `push-7`, passed on from the build.
`demo-report` starts on the same push, so its run is `demo-report.push-7`,
and each wake with `tag = "root"` reaches it, from any hop. A workflow
that waits by `root` must start on the same kind, or the same schedule, as
the first workflow of the chain. It needs one wait step per upstream and a
wake for each kind that upstream may send; two wakes may name one wait.

A load refuses a workflow that starts itself, and a ring of workflows
that start each other through `emit` or `emit_failed`.

### Post an event from a step or an agent

A step, or an agent beside flows, posts an event with the events CLI. It
starts every workflow whose `on` matches its kind, as any producer does:

```sh
events emit --source demo-deploy --title "deploy for $FLOWS_RUN ready" \
  --kind demo.deploy-ready --key "$FLOWS_RUN"
```

**Give it a key.** A step runs at least once: serve runs it again when a
stop or a crash cut it short. The events service keeps one event per
source and key, so a second post with the same key is the same event and
starts nothing new. Without a key each post is a new event, and each
starts another run downstream. `$FLOWS_RUN` stays the same across tries;
an agent uses the id of the thing it reports on, such as a commit. Use a
source of your own: flows' own emit uses source `flows` with the run id as
its key. To keep a fan-in by `root` working, pass the root on with
`--tag root=<value>`, taken from `.input.tags.root` on the step's stdin. The
load's ring check cannot see such an event, so a step that posts a kind its
own workflow starts on starts it again.

### See the pipeline

- `flows status` prints a second table, one line per item: what starts
  each workflow (STARTS ON), the kinds it emits (EMITS, the failed one
  marked `(failed)`), and the workflows each kind starts (STARTS NEXT, a
  wake marked `(wake)`).
- The status page has a Pipeline section with the same columns.
- `flows doctor` notes, in `kinds-have-producers`, each kind that a
  workflow starts or wakes on and no workflow emits. It is never a
  failure: here `demo.push` comes from outside flows.
- Each try's stderr goes to the workflow's log. Follow it with
  `tail -F ~/.local/state/flows/logs/demo-build.log`.

## Poll until done

Some jobs run elsewhere: one step starts the job, and the next must wait
until it is done. A run step with `until` polls. It runs in rounds, with a
durable pause between them, until a field of its JSON result says done.
`when` and `unless` run a step only when a field of an earlier result, or
of the run's input, says so. This file uses a schedule, a grant, a repeat
and a condition together, in `~/.config/flows/workflows/demo.toml`:

```toml
[workflow.demo]
schedule    = { daily = "07:30" }
emit        = "demo.done"
emit_failed = "demo.failed"
limit       = { tries = 80, per = "24h" }

[workflow.demo.grant]
hosts  = ["api.example.com"]
reads  = ["~/demo/config"]
writes = ["~/demo/out"]

[[workflow.demo.step]]
name = "start"
run  = ["~/.config/flows/bin/demo-start"]       # prints {"job":"j-17"}

[[workflow.demo.step]]
name   = "poll"
run    = ["~/.config/flows/bin/demo-status"]    # prints {"state":"running"} or {"state":"done","ok":true}
until  = { field = "state", equals = "done" }   # run again until this holds
every  = "1m"                                   # the pause between rounds
rounds = 30                                     # the cap
at_cap = "continue"                             # at the cap, go on; the default is "fail"

[[workflow.demo.step]]
name = "fetch"
run  = ["~/.config/flows/bin/demo-fetch", "--out", "~/demo/out"]
when = { step = "poll", field = "ok", equals = true }

[workflow.tell]
on = ["demo.done", "demo.failed"]

[[workflow.tell.step]]
name   = "warn"
run    = ["~/.config/flows/bin/demo-warn"]
unless = { input = "data.steps.poll.ok", equals = true }
```

The four commands stand for tools of your own; each prints one JSON object
on stdout. The paths a grant names must exist when serve starts:
`mkdir -p ~/demo/config ~/demo/out`.

What runs:

1. serve loads both workflows and writes a sandbox settings file for each.
   `flows status` shows the next 07:30 under NEXT, and in its pipeline
   table that `demo.done` and `demo.failed` start `tell`.
2. At 07:30 on 12 December, in a zone one hour ahead of UTC, the scheduler
   starts `demo.at-2026-12-12-0630z`. When the Mac sleeps through 07:30,
   the run starts once, within about a minute of the wake.
3. `start` runs in the sandbox `flows.demo`. It reaches `api.example.com`
   and reads `~/demo/config`; of the rest of `~` it reads only
   `~/code/bin` and the config directory.
4. `poll` prints `{"state":"running"}` in rounds 1 to 3. After each, the
   run sleeps a minute and holds no worker. `flows get` then shows it
   `waiting`, with `wake_at` at the end of the pause and
   `output.rounds.poll` counting the rounds. Round 4 prints
   `{"state":"done","ok":true}`, so `until` holds and that is the result
   of `poll`.
5. The `when` of `fetch` holds, so `fetch` runs and writes `~/demo/out`.
   The run completes after 6 tries, of the 80 its limit allows, and emits
   `demo.done` with the step results and `"rounds": {"poll": 4}` in its
   data.
6. `demo.done` starts `tell.demo.at-2026-12-12-0630z`, with that event as
   its input. Its `data.steps.poll.ok` is `true`, so the `unless` holds and
   `warn` is skipped: its result is `{"skipped":true}`.

The other ends: when the job is still running after 30 rounds,
`at_cap = "continue"` goes on with the last result, `{"state":"running"}`.
`fetch` is skipped, `demo.done` carries no `ok`, and `warn` runs. When
`start` fails all three of its tries, `demo.failed` goes out, the run
fails, and `warn` runs too. With `at_cap = "fail"` the run would fail at
the cap with `step "poll" did not reach until in 30 rounds`.

Each round is tried as the step says: `tries`, `backoff` and `timeout`
hold per round, `FLOWS_TRY` counts the tries of the round, and
`FLOWS_ROUND` says which round it is. A command reports through a field
of its JSON result, never its exit code: any exit but 0 is a failed try,
in a round too. A command that prints no JSON needs `sh -c` or `jq`
around it.

### Run a step only when

- `when` runs a step only when its condition holds, and `unless` skips it
  when its condition holds. A step has one of them at most; a wait step
  may have one too.
- A condition reads one field of one JSON document. `{ step, field,
  equals }` reads the result of an earlier step, and `{ input, equals }`
  the run's input. Without `equals` it holds when the field is there and
  is neither `null` nor `false`. There is no and/or, no comparison and no
  `else`.
- A skipped step runs nothing and uses no try. Its result,
  `{"skipped":true}`, is read like any other:
  `when = { step = "fetch", field = "skipped" }` holds when `fetch` was
  skipped.
- flows saves the decision of each condition and of each round, so a
  restart decides nothing again. A change to `rounds`, `every`, `at_cap`,
  `until` or what a condition tests never fails a run under way. Adding or
  removing a repeat or a condition does, like any change to the steps
  ([`config.md`](config.md#changing-a-workflow)).

[`config.md`](config.md#repeats-and-conditions) has the exact rules.

## Start on a Claude Code hook

[`examples/session-recap/`](examples/session-recap/README.md) starts on
`belt-ledger.session-end`, the event belt posts when a Claude Code session
ends. One workflow, in its sandbox, decides with no model whether the
session is worth a recap. A second one, with no sandbox, sends the prompts
the person typed to a model and keeps the recap as its run's result. Its
README says what is sent where, and why the model call cannot start
another recap. A test beside it runs both steps against fixtures.

## Commands

| Command | What it does |
|---|---|
| `flows serve` | Load the config, run the workflows, answer the API on `127.0.0.1:<port>`. |
| `flows start <workflow> <key> [--input <json>\|-]` | Start a run and print its id, `<workflow>.<key>`, alone on stdout. A run with that id that exists stays as it is: start prints its id, says so on stderr and exits 0. No `--input` means `null`. |
| `flows send <id> <name> [<json>\|-]` | Send a value to the wait step `name` of a run. No value sends `true`. A value sent early waits until the run gets there. |
| `flows cancel <id> [--reason <text>]` | Cancel a run. Its step under way is killed, and it runs no further step. |
| `flows get <id>` | Print a run as JSON. |
| `flows list [--workflow w] [--status s] [--prefix p] [--limit n] [-o json]` | List runs, oldest first, with what each waits on. |
| `flows wait [<id>...] [--prefix p]... [--for name] [--timeout d]` | Hold until a selected run waits on a wait step, or one selected by id has finished. Prints `{"reason": "waiting" \| "finished" \| "timeout", "run": {...}}`. |
| `flows status [-o json]` | Where serve is in the feed, the limits, and per workflow the runs pending, running, waiting and held, the next firing of its schedule, and its sandbox (`default`, `granted` or `OFF`). Lines under the table say why a schedule's newest firing has no run, what each grant adds, and warn of each workflow whose sandbox is off. A second table shows the [pipeline](#see-the-pipeline). |
| `flows doctor` | Run the checks in [`operating.md`](operating.md). |
| `flows docs` | Print the operating doc. |
| `flows version [-o json]` | Print the build. |

Every command takes `--port`, `--state-dir` and `--config` ([`config.md`](config.md)).
Each exits 0 on success and 1 on an error, with the message on stderr.
`flows wait` also exits 75 when serve shut down during the wait or could
not be reached: run the same wait again. A script that loops on `wait` may
see the same run twice. [`operating.md`](operating.md) has a loop to copy.

A run as `get` prints it:

```json
{
  "id": "demo.build-42",
  "workflow": "demo",
  "status": "waiting",
  "wait": "approve",
  "output": {"run": "demo.build-42", "workflow": "demo", "input": {}, "steps": {}, "shape": "..."},
  "created": "2026-12-12T10:00:00Z",
  "updated": "2026-12-12T10:00:02Z"
}
```

`status` is `pending`, `running`, `waiting`, `completed`, `failed` or
`cancelled`. A waiting run carries `wait` (the wait step it waits on),
`wake_at` or `held` (why a limit holds it). `wake_at` is when it is due
on a time: a retry, a wait limit, a limit window or the pause between
rounds of a repeat. `error` says why a run failed or was cancelled. `output` is the state document: the input, each finished
step's result and, in a run with a repeat, `rounds`, the rounds each
repeat has run.

## HTTP API

| Route | Answers |
|---|---|
| `POST /api/runs` | Body `{"workflow", "key", "input"}`. 201 `{"id", "created": true}`; 200 with `"created": false` when the run exists; 400 for a key that makes no valid run id; 404 for an unknown workflow. |
| `GET /api/runs` | `?workflow=&status=&prefix=&limit=`. 200 with an array of runs, oldest first; 400 for a bad status or limit; 404 for an unknown workflow. |
| `GET /api/runs/{id}` | 200 with the run; 400 for a bad id; 404 when there is no such run. |
| `POST /api/runs/{id}/values` | Body `{"name", "value"}`. 204; 400 when `name` is no wait step of the workflow (the error lists them); 404; 409 when the run has finished. |
| `POST /api/runs/{id}/cancel` | Body `{"reason"}`, or an empty body that still has the JSON content type. 204, also for a run already cancelled; 404; 409 for a completed or failed run. |
| `GET /api/wait` | `?id=&prefix=&for=&timeout=`, `id` and `prefix` repeatable, `timeout` a Go duration up to `30m` (the default). 200 `{"reason", "run"}`; 400 for a bad selection, such as a `for` that is no wait step of the selected workflows; 404 for an id with no run, or an id or prefix of no declared workflow; 503 when serve shut down or the client left. |
| `GET /api/state` | 200 with the feed, prune and limit state, and per workflow the counts and `schedule` (null without one): `spec`, `overlap`, `next`, `last`, `run`, `skipped` (`waiting` or `too_old`), `blocked_by`, `dropped`, `dropped_since_start`, `error`. Each workflow also has its pipeline: `starts_on` (`kinds`, `schedule`), `wakes_on`, `emits` (`completed`, `failed`) and `consumers` (`kind`, `workflow`, `via`: `on` or `wake`), and its `sandbox`: `mode` (`default`, `granted` or `off`), `label` (`flows.<workflow>`, empty when off), and `hosts`, `reads` and `writes`, what its grant adds. |
| `GET /` | The status page. |
| `GET /healthz` | 200 `ok`. |
| `GET /version` | The build: `version`, `commit`, `tag`, `build_time`. |
| `GET /webkit/` | Shared page assets. |

On every route:

- A `Host` other than `localhost`, `127.0.0.1` or `[::1]` with serve's own
  port is a 403.
- A request that changes state from another origin is a 403 (Go's
  cross-origin protection: `Sec-Fetch-Site`, else `Origin` against `Host`).
  curl and the CLI send neither, so they pass.
- A request body needs `Content-Type: application/json` (415 otherwise),
  at most 1 MiB, one JSON value and no unknown field (400 otherwise).
- An error is `{"error": "..."}`. A 500 says `flows: store fault: ...`.

```bash
curl -s -X POST localhost:7434/api/runs -H 'Content-Type: application/json' \
  -d '{"workflow":"demo","key":"k1","input":{"n":1}}'
```

## Security model

serve listens on `127.0.0.1` and authenticates no request: any process on
this machine can start, cancel and feed runs. A web page in a browser
can't. The `Host` check stops a page on a name rebound to `127.0.0.1`. The
origin check stops a cross-site POST. The JSON content type stops a form or
`text/plain` post, which a page may send anywhere unasked.

Steps run as the user that runs serve, with serve's environment, each in
its workflow's srt sandbox. serve itself runs outside the sandbox, as a
sandboxed process cannot give a step more than it has (`docs/adr/0063` at
the repo root).

- **The config directory is the trust boundary.** Anyone who can write it,
  or a file it links to, decides what runs and what each step reaches at
  serve's next start. No step can write it. A write grant is trust in the
  workflow that gets it, and the config author decides which one gets it.
- **The never-lists refuse the known ways a write grant can change what
  later runs.** The load refuses a grant that would reach a tool dir or
  its install prefix, or flows' own dirs. It also refuses one that would
  reach shell and tool settings and where their links lead, or a step's
  command. With a sandboxed workflow, it also refuses flows' own dirs and
  any step's command inside the temp dirs, which every step writes. These
  rules guard against mistakes and cannot be complete. A tool may find
  code by its own rules: a module dir, a virtual environment, a script
  passed as an argument. Keeping those out of a write grant stays the
  author's job ([config.md](config.md)).
- **A step can still drive flows, and every other local service.** Every
  port on loopback is open to every step, and serve authenticates nothing
  there. So a step of a tightly granted workflow can start a run of a
  widely granted one with input it picks, send a value to a wait, or
  cancel a run. It can also call any other service on this machine, and
  through it reach hosts or files its own sandbox denies. This risk is
  accepted: commands are fixed in the config, and a widely granted
  workflow must treat its input as untrusted data. Run no local service
  a step must not call.
- **`sandbox = "off"`** runs one workflow's steps with all the access of
  the user serve runs as. `flows status` and the status page warn of it.

## Status page

`http://localhost:7434/` is read-only: it has no buttons or forms. It reads
`/api/state` every 5 seconds and the run lists every 30 seconds, or at once
when a count moves, and stops while the tab is hidden. It shows:

- the feed (last read, a gap, an error), the global limit, the skip counts
  and the last prune pass;
- per workflow: workers and the runs pending, running, waiting and held,
  with the limit used and when it resets;
- the sandbox of each workflow: `default`, `granted` with the hosts,
  reads and writes its grant adds, or `off`, which also puts a warning over
  the page and a badge on the workflow's row;
- schedules, when a workflow has one: when it fires, the next start, and
  what became of the last firing (started, waits for a run, too old, did
  not start), with a badge: on time, waiting, skipped, late or error;
- runs that need a look: failed runs, held runs and runs waiting on a wait
  step, up to 20, each with its error and output;
- the 10 most recently finished runs;
- the pipeline, when a workflow starts on a kind or a schedule, wakes on a
  kind or emits one: per workflow, what starts it, what it emits, and the
  workflows that starts next.

When serve does not answer, the page says so and keeps the last data it
got.

## Where things live

- Config: `~/.config/flows/config.toml` and `~/.config/flows/workflows/*.toml`
- State: `~/.local/state/flows/` (`runs/<workflow>/<id>.json`, `limits.json`,
  `cursor.json`, `serve.lock`, `sandbox/`); see
  [`architecture.md`](architecture.md)
- Step logs: `~/.local/state/flows/logs/<workflow>.log`, then `.log.1`; one
  block per try (start, a `| ` line per stderr line, end), the last 1 MiB of
  stderr per try, a move to `.log.1` at 10 MiB, readable by the owner only.
  Prune never removes them
- Binary: `~/code/bin/flows`
- Sandbox settings: `~/.local/state/flows/sandbox/flows.<workflow>.json`,
  one per sandboxed workflow, written by serve at every start
- Web and API: `http://localhost:7434/`

## Develop

```bash
make test    # go test ./...  (hermetic: t.TempDir, never the real home)
make lint    # golangci-lint run ./...
make build   # ./flows
```

[`CLAUDE.md`](CLAUDE.md) is the guide for changing the code.

## Docs

- [config](config.md): flags, `config.toml`, workflow files, repeats and
  conditions, schedule keys, sandbox and grant keys, the step contract,
  workers, limits, emitted events, changing a workflow
- [architecture](architecture.md): packages, data flow, the state
  directory, the event feed
- [operating](operating.md): runtime behaviour, doctor checks, failure
  modes, first moves (also printed by `flows docs`)
- [why](why.md): why this service exists and why it has this shape
