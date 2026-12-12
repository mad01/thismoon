# flows configuration

flows reads two things: command-line flags with environment variables for
where it runs, and a config directory that declares what it runs. serve
reads the config directory once, when it starts. A change takes effect at
the next start of `flows serve`.

## Flags and environment variables

Persistent flags, accepted by every subcommand:

- `--port` (int, default `7434`): the port `flows serve` listens on, and
  the port every other command and `flows doctor` talk to. Falls back to
  `FLOWS_PORT`. A value of `FLOWS_PORT` that is not an integer warns once on
  stderr and uses `7434`.
- `--state-dir` (string): where serve keeps runs, limit counts, the feed
  cursor and its lock. Falls back to `FLOWS_STATE_DIR`, then to
  `$XDG_STATE_HOME/flows` when that variable holds an absolute path, then
  to `~/.local/state/flows`.
- `--config` (string): the config directory. Defaults to
  `$XDG_CONFIG_HOME/flows` when that variable holds an absolute path, else
  `~/.config/flows`. It has no environment variable.

A leading `~` in `--state-dir` or `--config` is expanded at startup, also
when it comes from the environment (launchd starts a process without a
shell, so nothing expands it before flows sees it).

serve listens on `127.0.0.1` only. The run commands reach it at
`http://localhost:<port>`.

## The config directory

```
~/.config/flows/
  config.toml           service settings; optional
  workflows/
    demo.toml           any number of files, each declaring one or more workflows
```

serve reads `config.toml` and every `*.toml` file directly in `workflows/`,
in name order. A missing directory or file means the defaults and no
workflows. A file that is not `.toml`, and a subdirectory, is ignored.

Loading is all or nothing. flows reads every file and collects every
error, so one bad file does not hide the next. But a config with any error
loads no workflow. `flows serve` stops with every error printed, and
`flows doctor` fails its `config-loads` check with the same list. A key
flows does not know is an error, so a typo is never ignored.

## config.toml

```toml
events_url  = "http://127.0.0.1:7430"
prune_after = "14d"

[limit]
tries = 300
per   = "24h"
```

| Key | Default | Meaning |
|---|---|---|
| `events_url` | `$EVENTS_BASE_URL`, else `http://127.0.0.1:7430` | The events service whose feed starts and wakes runs, and where `emit` sends. Must be an absolute `http` or `https` URL. |
| `prune_after` | `336h` (14 days) | How long a finished run is kept after its last change. Events older than this start and wake nothing. |
| `[limit]` | none | A limit on the tries of run steps across all workflows: `tries` per `per`. See [Limits](#limits). |

A span such as `prune_after`, `per`, `timeout` or a `backoff` entry is a
Go duration (`90s`, `10m`, `24h`) or whole days (`7d`), and must be above
zero. So there is no way to turn pruning off.

By default serve reads the events service on this machine. It only reads
the feed, from a cursor of its own. It writes to events only for a
workflow that sets `emit`.

Set `prune_after` no shorter than the time serve may be down. An event
older than `prune_after` is skipped when serve reads it (`too_old` in
`flows status -o json`), so a long outage drops the starts it would have
made.

## Workflow files

Each file under `workflows/` declares workflows as tables named
`[workflow.<name>]`, with their steps and wakes as arrays of tables under
the same name. One file may declare several workflows; a name declared in
two files is an error.

```toml
[workflow.demo]
on      = ["demo.built", "demo.retry.*"]   # event kinds that start a run
workers = 2                                # runs that advance at once
limit   = { tries = 20, per = "24h" }      # tries of this workflow's run steps
emit    = "demo.reviewed"                  # event sent when a run completes

[[workflow.demo.step]]
name    = "check"
run     = ["~/bin/demo-check", "--quick"]  # argv, no shell
tries   = 3
backoff = ["30s", "5m"]
timeout = "10m"

[[workflow.demo.step]]
name = "approve"
wait = "2d"                                # or "0" for no limit

[[workflow.demo.wake]]
kind = "demo.approved"                     # events of this kind
tag  = "build"                             # carry the run's key in this tag
wait = "approve"                           # and go to this wait step
```

### Workflow keys

| Key | Default | Meaning |
|---|---|---|
| name | required | The `<name>` in `[workflow.<name>]`: 1 to 24 of `a-z`, `0-9` and `-`. No dot, since a run id is `<workflow>.<key>`. |
| `on` | none | Event kinds that start a run. An entry is an exact kind (`demo.built`) or a prefix with `.*` after it: `demo.*` matches `demo.built` and `demo.a.b`, not `demo`. A workflow with no `on` starts only by hand. |
| `workers` | `1` | How many runs of this workflow advance at once. See [Workers](#workers). |
| `limit` | none | `{ tries = N, per = "<span>" }`: a cap on the tries of this workflow's run steps. See [Limits](#limits). |
| `emit` | none | An event kind. When a run completes, flows sends one event of this kind. See [Emitted events](#emitted-events). |
| `step` | required | One or more steps, run in order. |
| `wake` | none | Rules that send events to a wait step of a run. |

An event kind is 1 to 64 of `a-z`, `0-9`, `.`, `_` and `-`, starting with
a letter or digit, the same rule the events service applies.

### Step keys

Each `[[workflow.<name>.step]]` is a run step or a wait step: it has
`run` or `wait`, never both.

| Key | Step | Default | Meaning |
|---|---|---|---|
| `name` | both | required | 1 or more of `a-z`, `0-9` and `-`, unique in the workflow. A name that starts with `_` is refused: flows keeps those for its own steps. |
| `run` | run | required | The command as an argv list, run with no shell. See [Commands](#commands). |
| `tries` | run | `3` | How many times the command is tried in all, the first try included, before the step fails. At least 1. |
| `backoff` | run | `["10s", "1m"]` | The pause before each next try. The last entry repeats. |
| `timeout` | run | `30m` | The limit on one try. When it passes, the command's process group is killed and the try fails. |
| `wait` | wait | required | How long the step waits for a value: a span, or `"0"` for no limit. |

`tries`, `backoff` and `timeout` on a wait step are an error.

A wait step finishes when a value arrives: from a wake rule, `flows send`
or `POST /api/runs/{id}/values`. Its result is that value. A value sent
before the run reaches the step is kept until it gets there. When the time
limit passes first, the step's result is `{"timed_out":true}` and the run
goes on to the next step; it does not fail.

### Commands

`run[0]`, the command, is one of:

- an absolute path: `/usr/local/bin/demo-check`;
- a path that starts with `~/`: `~/bin/demo-check`;
- a bare name: `jq`. serve looks it up on its own `PATH` when it loads the
  config and keeps the absolute path it found.

A bare name that is not on serve's `PATH` is an error at load, which names
the `PATH` it searched. So a missing tool stops serve when it starts, not
three tries into a run. A launcher such as launchd starts serve with a
short `PATH`, often `/usr/bin:/bin:/usr/sbin:/sbin`: give serve a longer
one, or give the step an absolute path. The `flows` recipe gives serve
`~/code/bin`, Homebrew, `/usr/local/bin` and the system dirs. A relative
path with a slash (`./check.sh`, `bin/check`) is an error: a step runs in
the home directory, not beside the config.

A leading `~` in any element of `run` is the home directory when the step
runs: `["demo-check", "--out", "~/demo/out"]` works.

### Wake keys

A wake sends events of one kind to a wait step of a run. The run is
`<workflow>.<value of the event's tag>`.

| Key | Meaning |
|---|---|
| `kind` | The event kind, matched exactly. A `.*` prefix is not allowed here. |
| `tag` | The event tag whose value is the run's key. |
| `wait` | The name of a wait step of this workflow. |

The value the wait step gets is the whole event as the events service
serves it.

### What a load refuses

Each error names the file, the workflow and the step or wake it is about.

- In `config.toml`: an unknown key; an `events_url` that is not an absolute
  `http` or `https` URL; a `prune_after` that is not a span above zero; a
  `[limit]` with `tries` below 1 or a `per` that is not a span above zero.
- A workflow file that does not parse, and any key flows does not know,
  such as `timout` for `timeout`.
- A workflow name that does not match the rule, or a name declared in two
  files.
- `workers` below 0. (`0` means the default, 1.)
- An `on` entry or an `emit` that is not an event kind.
- A workflow that starts itself: its `emit` matches one of its own `on`
  entries, so each run would start the next.
- Workflows that start each other in a ring: `a` emits a kind that starts
  `b`, and `b` emits one that starts `a`. The error names each hop.
- A workflow with no steps; a step with no name, a bad name, a name that
  starts with `_`, or a name an earlier step uses.
- A step with both `run` and `wait`, or neither.
- A run step with an empty `run`; a command that is a relative path with a
  slash; a bare command name not on serve's `PATH`; `tries` below 1; a
  `backoff` or `timeout` that is not a span above zero.
- A wait step with `tries`, `backoff` or `timeout`, or a `wait` that is
  neither a span nor `"0"`.
- A wake whose `kind` is not an event kind, whose `wait` names no wait step
  of the workflow, or that has no `tag`.

## The step contract

A run step runs its command once per try. What the command gets:

| Input | Value |
|---|---|
| argv | `run`, with a leading `~` in each element expanded. There is no shell, so a pipe or a `$VAR` in an element is passed as it is. For shell syntax, run `["sh", "-c", "..."]`. |
| Working directory | The home directory of the user serve runs as. |
| Environment | serve's own, with `PWD` set to the home directory, plus `FLOWS_RUN` (the run id, such as `demo.build-42`), `FLOWS_STEP` (the step name) and `FLOWS_TRY` (the number of this try, 1 for the first). |
| stdin | The state document, one JSON object, shown below. |

```json
{
  "run": "demo.build-42",
  "workflow": "demo",
  "input": {"id": "<event id>", "source": "demo", "kind": "demo.built", "key": "build-42", "title": "build 42 done"},
  "steps": {"check": {"build": "build-42", "ok": true}},
  "shape": "3f2a9c01b7de"
}
```

| Field | Meaning |
|---|---|
| `run` | The run id. |
| `workflow` | The workflow name. |
| `input` | The run's input: the whole event that started it, the `--input` of `flows start`, or `null`. |
| `steps` | The result of each declared step that has finished, by name. |
| `shape` | A hash of the kind and name of each step, in order, as the run first saw them. See [Changing a workflow](#changing-a-workflow). |

What flows does with the outcome:

| Outcome | What flows does |
|---|---|
| Exit 0 | The try succeeds and stdout is the step's result. Output that is valid JSON stays JSON. Anything else becomes a JSON string, less one trailing newline, so empty output is `""`. |
| Exit 0 with stdout over 64 KiB | The step fails for good, with no try left: another try would repeat the command's side effects to the same end. |
| Any other exit, a command that fails to start, or the timeout | The try fails. Its error holds the exit code (or `timed out after <timeout>`) and the last 2 KiB of stderr. The next try comes after the backoff. Once the tries run out, the run fails, and its error names the step. |
| A background process keeps stdout or stderr open after the command exits | The try fails 5 seconds after the exit. |

On the timeout, on `flows cancel`, and when serve stops, flows kills the
command's whole process group. A process that leaves the group (`setsid`,
a daemon) is not killed with it.

**A step runs at least once.** A try cut short by serve stopping or
crashing is not a failed try: the step runs again when serve starts, with
the same `FLOWS_TRY`. A command that exits 0 just before serve dies, before
its result is saved, also runs again. Write steps that are safe to repeat,
for example by using `$FLOWS_RUN` and `$FLOWS_STEP` as the key of the work
they do. Once a step's result is saved, it never runs again for that run.

`demo-check` in [A first workflow](README.md#a-first-workflow) is a small
step in shell.

While a step waits for its next try, the run is `waiting` with `wake_at`
set. The failed try's error is not in the API: the run keeps an error only
once the step has failed for good. The run file counts the failed tries:
`jq .steps ~/.local/state/flows/runs/<workflow>/<id>.json`.

## Workers

`workers` caps how many runs of one workflow advance at once, so at most
that many of its steps run commands at the same time. A run that waits on
a value, a retry pause or a limit holds no worker. When one advance ends, a
free worker takes the next due run at once. Each workflow has its own
workers: a slow workflow does not hold up another.

## Limits

A limit caps the tries of run steps in a fixed window: `tries` per `per`.
The global `[limit]` in `config.toml` counts the tries of every workflow
together, and a workflow's own `limit` counts its own. A try counts in both
windows at once.

- A window opens at the first counted try and ends `per` later. The next
  try after that opens a new one.
- Only tries of declared run steps count: not wait steps, and not the steps
  flows adds itself. A try that runs again after serve stopped counts again.
- When a window is full, the try is **held**: the run is saved as `waiting`,
  with `held` set to the reason (`global limit: 300 tries per 24h`, or
  `limit demo: 20 tries per 24h`) and `wake_at` at the end of the window.
  A held try uses up no try of the step and changes no backoff. It runs
  when the window ends. A run held by one limit counts in neither window.
- The counts are saved to `limits.json` before a try is granted. When that
  save fails, the try is held for a minute, with the reason
  `limit counts not saved: ...`. A `limits.json` that cannot be read stops
  serve at start, since resetting the counts would lift the cap.
- A changed limit keeps a saved window's start. A shorter `per` can end the
  window at once, and a longer one stretches it. A lower `tries` holds the
  next try while the count is at or above it. Removing a limit drops its
  counts at the next save.

`flows status` shows each limit as `used/tries tries per <span>` with the
time its window resets, and counts held runs in the `HELD` column.

## Emitted events

A workflow with `emit` set ends each completed run with a step of its own,
`_emit`, that posts one event to the events service:

| Field | Value |
|---|---|
| `source` | `flows` |
| `level` | `info` |
| `title` | `<run id> completed` |
| `kind` | the workflow's `emit` |
| `key` | the run id |
| `tags` | `workflow=<name>`, `run=<run id>` |
| `data` | `{"run": ..., "workflow": ..., "steps": {...}}` |

`data` leaves out the run's input. When the step results would make it
larger than 256 KiB, `steps` is left out and `"steps_left_out": true` is set;
`flows get <run>` shows them. Only a completed run emits: a failed or
cancelled one does not.

The emit step is tried for about three days, the pause growing from 10
seconds to 15 minutes, so the run stays unfinished, its work done, while
events is down. A refusal that a retry cannot change (a 4xx other than 408
or 429) fails the run at once. The events service keeps one event per
source and key, so a retried emit is still one event.

The key is the run id, so a run started by an emitted event has the first
run's id in its own. When `demo` emits for `demo.build-42`, a workflow
`notify` that starts on that kind runs as `notify.demo.build-42`. A run id
longer than 128 characters is not started (`bad_id` in the skip counts).

## Changing a workflow

**Let runs finish, or cancel them, before you change a workflow's steps.**
A run records the kind and name of each step, in order, when it first
advances. Then serve may advance it under steps that differ: a step added,
removed, renamed or moved, or a run step made a wait step. The run then
fails at once, before it runs a command, with the error `the steps of
workflow <name> changed since this run started (was ...; now ...); start
it again`. A run that has not advanced yet takes the new steps.

A change to a step's `run`, `tries`, `backoff`, `timeout` or `wait` length
alone is no change to the steps, and neither is a change to `on`,
`workers`, `limit`, `emit` or the wakes. Runs under way pick it up at the
next start of serve.

Before you restart serve with new steps, run `flows doctor`: its
`steps-unchanged` check lists the unfinished runs that would fail.

Removing a workflow from the config leaves its runs on disk under
`runs/<workflow>/`, and nothing runs them. `flows doctor` fails its
`run-dirs-declared` check until you declare the workflow again or remove
the directory by hand.

## Check a config

`flows doctor` loads the config the next serve would load, with no serve
running: read its `config-loads` line, which lists every error. It looks
up a bare command name on the `PATH` of the shell that runs it, which may
hold more than serve's. So a pass there does not prove that serve finds the
command. `recipes/flows/CLAUDE.md` gives the PATH the recipe hands serve
and the `env PATH=... flows doctor` line that checks with it. A running
serve keeps the config it started with until you restart it.

[A first workflow](README.md#a-first-workflow) in the README is a full
example: a workflow file, a step script, and one run from start to the
event it emits.
