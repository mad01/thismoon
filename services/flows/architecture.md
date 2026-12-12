# flows architecture

## Overview

flows runs declared workflows. At runtime one process, `flows serve`,
listens on `127.0.0.1:7434` and is the only writer of the state directory.
It loads the config, follows the events service's feed, advances runs with
the `kit/workflow` helper (`docs/adr/0060` at the repo root), and answers
the JSON API and the status page. Every other command is a thin HTTP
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
                    error, the check for workflows that start each other
  flow/             one declared workflow as a workflow.Func: the state document,
                    the step shape, and the step contract (runCommand)
  app/              the core, no HTTP: one Engine per workflow, the tick loops,
                    dispatch of feed events, emit, prune, the hub, wait, state
  app/apptest/      a clock a test moves by hand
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
anything in it. It loads the config: any error stops it. Then `app.New`
builds one `workflow.Engine` per workflow, over its own store directory
`runs/<workflow>/`, with that workflow's `workers` and a gate that asks the
limiter before each try. It reads every run once to fill the hub, and logs
each run directory of a workflow the config no longer declares; it starts
no engine for one and removes nothing.

`App.Run` first reads the event feed to its head (catch-up), so the runs
that events started while serve was down exist before the first tick. When
events cannot be read, that is logged and serve goes on. Then it runs, side
by side: one tick loop per workflow, the feed reader, and the prune loop.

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
   at once. A run step asks the gate (the limiter), then runs its command
   (`runCommand`, the step contract in `config.md`). A wait step takes a
   value sent to the run, or suspends the run.
4. After each finished step the run's output is set to the state document,
   so `flows get` shows the results so far.
5. With `emit` set, a last step `_emit` posts the completed run's event.

A step that waits for a value, a retry, a wait limit or a limit window ends
the advance; the run is saved `waiting` and holds no worker.

### Emit

`_emit` posts to `events_url` with `kit/notify`, under a 10 second timeout
per try, tried for about three days. A 4xx other than 408 and 429 fails the
run at once. Steps whose names start with `_` are never counted by a
limit.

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
`emit`.

## Storage

The state directory, `~/.local/state/flows/` by default:

```
serve.lock                  the lock serve holds while it runs
cursor.json                 {"after":"<event id>"}: the feed was handled up to here
limits.json                 {"global":{"start":...,"used":N},"workflows":{"demo":{...}}}
runs/<workflow>/<id>.json   one file per run: status, input, each step's result,
                            values sent ahead of their wait, output
```

Every file is written to a temp file beside it (`.<name>.<digits>`) and
renamed into place, so a reader sees the old file or the new one. serve
removes the temp files a crash left before it reads `cursor.json` and
`limits.json`. Only serve writes here (`docs/adr/0037`); `flows doctor`
only checks that the directory opens and lists `runs/`. The files are
plain JSON: `jq` reads them.

## Interfaces

The HTTP API, the security model and the CLI are in the
[README](README.md). Config is in [`config.md`](config.md). The status page
is `index.html`, embedded and served at `GET /`; it builds itself in the
browser from `/api/state` and `/api/runs` (`docs/adr/0005`).
