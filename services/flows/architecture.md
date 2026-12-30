# flows architecture

## Overview

flows runs declared workflows. At runtime one process, `flows serve`,
listens on `127.0.0.1:7434` and is the only writer of the state directory.
It loads the config, follows the events service's feed, starts the
firings of schedules, advances runs with the `moon-kit/workflow` helper
(`docs/adr/0060` at the repo root), and answers the JSON API and the
status page. Every other command is a thin HTTP
client of serve. The shape of the service, config-declared workflows with
one engine each and a feed reader with its own cursor, is recorded in
`docs/adr/0062`.

## Structure

```
cmd/flows/          entrypoint; delegates to internal/cli, exits 75 for a wait to ask again
embed.go            package flows: the embedded operating doc, Facts, default port and state dir
internal/
  cli/              cobra commands: serve, start, send, cancel, get, list, wait,
                    status, doctor, docs, version
  config/           Load: config.toml and workflows/*.toml, defaults, every load
                    error, the check for workflows that start each other, the
                    grant checks and the render of each workflow's srt settings
  flow/             one declared workflow as a workflow.Func: the state document,
                    the step shape, repeats and skips, and the step contract
                    (runCommand)
  cond/             the condition of until, when and unless, pure: one field
                    of one JSON document, and what a load refuses in it
  app/              the core, no HTTP: one Engine per workflow, the tick loops,
                    dispatch of feed events, the scheduler, emit, prune, the
                    hub, wait, state, the sandbox settings and srt-run
  app/apptest/      a clock a test moves by hand
  schedule/         the time math of a schedule, pure: the newest and next
                    firing, the run key of a firing
  feed/             the reader of the events feed and its cursor file
  limit/            try counts in fixed windows, saved to limits.json
  server/           the HTTP API, the Host and Origin guard, the status page
                    (index.html, rendered in the browser)
  client/           the HTTP client the CLI uses
  atomicfile/       temp-and-rename writes for the small state files
```

## Data flow

### Start

`serve` creates the state directory and takes `serve.lock` before it reads
anything in it. It loads the config: any error stops it. Load checks each
sandboxed workflow's grant against this machine (the never-lists in
`config/grant.go`) and renders its srt settings with `access.Render`, so a
refused grant is a load error. serve itself runs outside srt
(`docs/adr/0063`). `app.New` first readies the sandboxes
(`app/sandbox.go`): it stops when `SRT_RUN` is in serve's environment,
finds `srt-run` on serve's PATH once when a workflow is sandboxed. It
refuses a `sandbox` dir that is a link or not a directory, writes each
workflow's settings to `sandbox/flows.<workflow>.json`, and removes
the other files there. Then it builds one `workflow.Engine` per workflow,
over its own store directory
`runs/<workflow>/`, with that workflow's `workers` and a gate that asks the
limiter before each try. It reads every run once to fill the hub, and logs
each run directory of a workflow the config no longer declares; it starts
no engine for one and removes nothing.

`App.Run` first reads the event feed to its head (catch-up), so the runs
that events started while serve was down exist before the first tick. When
events cannot be read, that is logged and serve goes on. Then it runs, side
by side: one tick loop per workflow, the feed reader, the scheduler and the
prune loop.

### From an event to a run

The feed reader hands each page of events to the dispatcher, which takes
the events in order. For each event:

1. It finds the workflows whose `on` matches the kind, and the wakes whose
   `kind` equals it. An event that matches neither is passed over.
2. An event older than `prune_after` (by the time events stored it) starts
   and wakes nothing, and counts as `too_old`: its run may have been pruned,
   and a replayed event must not start it again.
3. A start: the run id is `<workflow>.<event key>`, or `<workflow>.<event
   id>` when the event has no key, and the input is the whole event. An id
   that is not a valid run id counts as `bad_id`; a run with that id that
   exists stays as it is and counts as `exists`.
4. A wake: the run id is `<workflow>.<the event's tag>`, and the event is
   sent as the value for the wake's wait step. No such tag counts as
   `no_tag`, an invalid id as `bad_id`, no such run as `not_found` and a
   finished run as `finished`.

The six skip counts are in `GET /api/state` under `feed.skipped`, since
serve started. A page counts once it is handled in full. A store fault
stops the page: the reader keeps its cursor and hands the page again. The
starts and wakes done before the fault then repeat harmlessly. A start of
a run that exists starts nothing, and a wake sends the same value again. Each
workflow that got a start or a wake is poked.

### From a firing to a run

The scheduler (`app/schedule.go`) is one loop over the workflows with a
`schedule`; with none it ends at once. Each look reads the clock and, per
workflow, takes the newest firing at or before now (package `schedule`,
which takes the time and the zone, so tests pass a fake clock and a fixed
zone). It starts the run `<workflow>.at-YYYY-MM-DD-HHMMz` unless:

1. a run with that id exists: the firing started before, also before a
   restart;
2. the firing is older than `prune_after`: the dispatcher's boundary, so a
   pruned run is not started again;
3. `overlap` is `"wait"` and a run of an earlier firing is in the hub, so
   unfinished (held runs too). Its id is `<workflow>.` and a whole firing
   key (`schedule.IsKey`), so a run started by hand as `<workflow>.at-test`
   holds no firing back.

Every firing of a look starts before any tick loop is poked. Then the loop
waits for the next firing or `ScheduleLook` (one minute), whichever comes
first. A look decides from the time it reads, never from how long the wait
took: a timer that stops while the Mac sleeps delays a missed firing by at
most a minute after the wake, and older missed firings are never started.

What the last look found is in `GET /api/state` under
`workflows[].schedule`: the next and the newest firing, its run, and why
it has none (`skipped`: `waiting` with `blocked_by`, or `too_old`). It
also counts the firings dropped while they waited: `dropped` since serve
started, and `dropped_since_start` since a firing last started. `error`
holds a read or start fault. Doctor and the status page fail a wait only
on `dropped_since_start`: an older drop says nothing about the run waited
for now. No schedule state is written to disk: a restart rebuilds it from
the clock and the run ids, and both counts start again at 0.

### Advancing a run

Each workflow has a tick loop. It calls `Engine.Tick`, which advances every
due run, up to `workers` at once, and keeps its workers busy: when one
advance ends, the next due run takes the free worker. Then the loop sleeps
until the next wake time Tick returned, a poke (a start, a value, a cancel,
a feed page), or 30 seconds after an error. An error is logged once until
it changes.

An advance runs the workflow's function from the top (package `flow`):

1. It reads the input and records the run's step shape in a step of its
   own, `_shape`, the first time; later advances get the saved shape back.
2. When the saved shape is not the declared one, the run fails before any
   command runs.
3. Each declared step in order: a finished step returns its saved result
   at once. A step with `when` or `unless` first decides whether it runs
   (see [Rounds and skips](#rounds-and-skips)). A run step asks the gate
   (the limiter), then runs its command (`runCommand`, the step contract
   in `config.md`) through `srt-run` under its workflow's settings, or
   bare when its sandbox is off, and appends the try's block to the
   workflow's log (`app/steplog.go`). A run step with `until` does this
   once per round. A wait step takes a value sent to the run, or suspends
   the run.
4. After each finished step the run's output is set to the state document,
   so `flows get` shows the results so far.
5. With `emit` set, a last step `_emit` posts the completed run's event.
6. A declared step fails for good with a `*workflow.StepError` of the
   step or of one of its rounds, or as a repeat at its cap with `at_cap =
   "fail"`. With `emit_failed` set, a step `_emit_failed` then posts the
   failed run's event, and the run fails with the step's error. A cancel,
   a suspension, a store fault and a changed shape post nothing, and nor
   does an `_emit` that fails for good: it is no declared step.

A step that waits for a value, a retry, a wait limit, a limit window or
the pause between rounds ends the advance. The run is saved `waiting`
and holds no worker.

### Rounds and skips

A repeat and a condition are built from the helper's own parts, with no
change to `moon-kit/workflow`. A name there is a free string, used once per
run, and an entry is never removed, so each round takes new names:

- Round n of a repeat is `workflow.Step(r, "<name>#<n>", ...)`, retried
  with the step's `tries` and `backoff`, so a failed try is tried again
  inside its round. Its function runs the command and decides the round
  from the result, under `until`, `rounds` and `at_cap` as they are then.
  The step saves the decision: `{}` when the repeat goes on (the result is
  dropped), `{"end":"met","result":...}`, or at the cap `{"end":"fail"}`
  or `{"end":"continue"}` with the result. A replay reads the saved
  decision and never decides again, so a changed `until`, `rounds` or
  `at_cap` reaches only the rounds not yet run.
- After a round that goes on, `r.Sleep("<name>#<n>.pause", every)` ends
  the advance until the pause is over.
- `rounds` in the state document counts the rounds that ended, and is
  saved as the run's output whenever the advance leaves the repeat. The
  step's result in `steps` is set once, from the round that ended it. A
  cap with `fail` fails the run like a step that failed for good.
- A step with `when` or `unless` first runs `workflow.Step(r,
  "_if.<name>", ...)`. It reads the condition's document, an earlier
  step's result or the run's input, with package `cond`, and saves `true`
  or `false`. On `false` the step's result is `{"skipped":true}` and
  nothing else of it runs.
- The gate asks about each try of a round under the round's name, so a
  `limit` counts it; it skips `_if.<name>` for its leading `_`, as it
  skips `_shape` and the emit steps.
- `ShapeOf` writes the kind `repeat` for a step with `until` and adds a
  `?` for a step with `when` or `unless`. Nothing else of either enters
  the shape, so a change to their values fails no run, and a file with
  neither keeps the hash it had.

Each round adds two entries to the run file, its step and its pause,
about 200 bytes in all. A repeat at the cap of 1000 rounds so leaves a
run file of about 200 KB. The state document keeps one count per repeat
and one result per step, so it stays small.

### Emit

`_emit` and `_emit_failed` post to `events_url` with `moon-kit/notify`, under a
10 second timeout per try, tried for about three days. A 4xx other than 408
and 429 fails the run at once. Steps whose names start with `_` are never
counted by a limit. The event's key is the run id, and its tags are
`workflow`, `run` and `root`. `root` is the `tags.root` of the event that
started the run, else the run's own key, so every event of one chain
carries the key of the run that began it. A workflow that starts on the
same kind or schedule as that first run has the same key, so its wakes by
`tag = "root"` reach it from any hop: that is how one run waits for
several upstreams.

### The pipeline graph

`config.Graph` (`config/graph.go`) is pure: from the config alone it builds
one node per workflow, with its `on` entries, its schedule, the kinds its
wakes name, the kinds it emits, the workflows each emitted kind starts
(`on`) or wakes (`wake`), and the kinds it listens on that no workflow
emits. Load uses it for the ring check. `App.State` adds it to each
workflow's row of `GET /api/state`, which `flows status` and the page
show, and the doctor's `kinds-have-producers` reads it from the config on
disk. A producer outside flows, such as a step or a watcher that runs
`events emit`, is not in it.

### Wait

`GET /api/wait` and `flows wait` read the hub, not the run files. The hub
holds the latest state of every unfinished run, kept current by a store
wrapper that publishes each saved run, and wakes every held wait on each
save. A finished run leaves the hub. A wait by id reads that run's file once
per look when it is not in the hub, to see whether it has finished.

### Prune

Once the catch-up is done, and then every hour, the prune loop removes from
each engine the finished runs whose last change is older than
`prune_after`. The boundary matches the dispatcher's: a run is removed only
once its starting event, which is older than the run's last change, can no
longer start it again. The counts of the last pass (`removed`, `refused`
for a run in use, `failed`) are in `GET /api/state` under `prune`, and each
distinct fault is logged once while it lasts.

### Stop

SIGINT or SIGTERM ends serve's context. The HTTP server gets 5 seconds for
requests under way; a held wait ends at once with a 503. A step whose
command is running is killed with its process group, and is not a failed
try: it runs again on the next start.

## The event feed

serve reads `GET <events_url>/api/feed?after=<cursor>&limit=200&wait=30s`:
the events that carry a kind, oldest first after the cursor
(`docs/adr/0061`). A read with nothing new holds for up to 30 seconds and
returns at once when an event arrives.

- The cursor is saved to `cursor.json` only after the whole page is
  handled, so a crash or an error replays the page: delivery is at least
  once, and the dispatcher is safe to repeat.
- With no `cursor.json`, the reader starts at the head of the feed, so a
  new or wiped state directory skips the events already there.
- A `cursor.json` that cannot be read, has no `after`, or holds `head` is
  not guessed around: the feed is not read at all, the log and `flows
  status` say why, and the rest of serve runs. Fix the file, or remove it
  to start at the head, and restart serve.
- A failed read, handle or save is logged once and tried again every 5
  seconds; the reader never stops on an error.
- A page with `gap: true` means events dropped events serve had not read.
  serve logs it once and shows it in `flows status` and `flows doctor`
  until it restarts. What was dropped cannot be read again.

serve only reads the feed. It writes to events only for a workflow with
`emit` or `emit_failed`.

## Storage

The state directory, `~/.local/state/flows/` by default:

```
serve.lock                  the lock serve holds while it runs
cursor.json                 {"after":"<event id>"}: the feed was handled up to here
limits.json                 {"global":{"start":...,"used":N},"workflows":{"demo":{...}}}
runs/<workflow>/<id>.json   one file per run: status, input, each step's result
                            (each round and pause of a repeat too), values sent
                            ahead of their wait, output
logs/<workflow>.log         one block per try of a run step: start, each stderr
                            line, end; the last 1 MiB of stderr per try
logs/<workflow>.log.1       the log as it was when it passed 10 MiB
sandbox/flows.<workflow>.json  the srt settings a sandboxed workflow's steps run
                            under, rewritten at every start; the rest removed
```

A log is appended to, a whole block at a time, and only the owner can
read it (`0600`). Prune never removes a log. The settings in `sandbox/`
are owner-only too, and no step reads or writes the state directory.
Every other file is written
to a temp file beside it (`.<name>.<digits>`) and renamed into place, so a
reader sees the old file or the new one. serve
removes the temp files a crash left before it reads `cursor.json` and
`limits.json`. Only serve writes here (`docs/adr/0037`); `flows doctor`
only checks that the directory opens, lists `runs/`, and compares the
files in `sandbox/` with the config. The files are plain JSON: `jq` reads
them.

## Interfaces

The HTTP API, the security model and the CLI are in the
[README](README.md). Config is in [`config.md`](config.md). The status page
is `index.html`, embedded and served at `GET /`; it builds itself in the
browser from `/api/state` and `/api/runs` (`docs/adr/0005`).
