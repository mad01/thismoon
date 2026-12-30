# ADR-0062: flows runs workflows declared in config, one engine each, started by the events feed

**Date:** 2026-12-12
**Status:** Accepted, amended 2026-12-12

**Scope:** `services/flows`: the config, the workflow function, the app,
the feed reader and the HTTP server. Builds on ADR-0060 (`moon-kit/workflow`)
and ADR-0061 (the events feed). ADR-0037 holds for its store.

## Context

`moon-kit/workflow` runs durable workflows written as Go functions. The events
service is a log that readers follow with their own cursor. Work that
should start when something happens on the machine needs a service that
joins the two: it turns events into runs, runs the work, and keeps the
state through restarts.

The choices below are hard to undo once workflow files and run stores
exist. The alternatives were not recorded.

## Decision

- **Workflows are declared in config, and a step is a command.** A
  workflow is a table in `workflows/*.toml`; a run step is an argv run with
  no shell, with the run's state document as JSON on stdin and its result
  on stdout. A wait step waits for a value. No workflow is Go code in
  flows.
- **One `workflow.Engine` per workflow**, each over its own store
  directory `runs/<workflow>/` with its own `workers`. A run id is
  `<workflow>.<key>`, and the part before the first dot picks the engine.
  One limiter, `limits.json`, counts the tries of all of them.
- **Events start and wake runs through the feed.** serve reads
  `GET /api/feed` with a cursor it saves itself, after it has handled a
  whole page. An event starts `<workflow>.<event key>` (or the event id)
  for each workflow whose `on` matches its kind, and a wake sends it to a
  wait step of the run its tag names. A repeat starts nothing new. With no
  cursor the reader starts at the head; with a cursor it cannot read, it
  reads nothing rather than guess.
- **Strict at every edge.**
  - A config with any error loads nothing, and a bare command name that
    is not on serve's PATH is such an error, so a missing tool stops serve
    at start.
  - A run records the kind and name of its steps when it first advances.
    A run whose steps changed fails before it runs a command; flows does
    not move it onto the new steps.
  - serve listens on loopback only and authenticates nothing. It refuses a
    Host that is not a loopback name with its port, a cross-origin request
    that changes state, and a body that is not `application/json`.

## Consequences

- A tool in any language can be a step, and a new workflow needs no build.
  The price is a process per try and a contract of JSON on stdin and
  stdout, with a 64 KiB result.
- Delivery is at least once, from the feed and for each step: a step must
  be safe to repeat.
- A slow workflow cannot hold up another, but each engine scans its own
  store, and a workflow removed from the config leaves runs that nothing
  runs.
- Changing a workflow's steps means letting its runs finish or cancelling
  them first. `flows doctor` lists the runs a change would fail.
- Any local process may drive flows; a web page may not. A need for a
  remote caller, or for runs that survive a change of their steps, is the
  reason to revisit this.

## Amendment (2026-12-12): the clock is a second trigger

flows becomes the home of timed jobs, so a workflow may start on the clock
as well as on events. The owner chose to run a missed firing once and to
let a firing wait for the run before it, as launchd does.

- **`schedule` starts runs.** `{ every = "<whole minutes>" }` fires on a
  grid from 1970-01-01 00:00 UTC; `{ daily = "HH:MM" }` once per local
  date, in the zone serve read on start. A workflow may have `on` and
  `schedule`.
- **The run id is the schedule state.** A firing starts
  `<workflow>.at-YYYY-MM-DD-HHMMz`, its instant in UTC, and nothing else is
  saved. A start of an id that exists starts nothing, so a firing starts at
  most once, across a restart too.
- **Each look decides from the wall clock.** The scheduler looks at each
  firing and at least once a minute, and takes the newest firing at or
  before now. flows never wakes the Mac: after a sleep or a downtime the
  newest missed firing starts once, within about a minute, and older ones
  are dropped. A firing older than `prune_after` never starts, the same
  boundary as an event's.
- **One run at a time by default.** With `overlap = "wait"` a firing waits
  while a scheduled run of the workflow is unfinished, and a newer firing
  takes a waiting one's place. `overlap = "start"` runs them side by side.
- **Strict loading stays.** One bad workflow file still stops serve, and
  with it every timed job.

Consequences: a timed job runs only while serve runs, and a restart kills
its steps under way, which run again. Each firing leaves a run file until
`prune_after`, so a 1 minute job leaves 1,440 a day; a `prune_after` per
workflow is the fix, when such a job comes. Only `every` and `daily`
exist: a job that needs weekdays or cron syntax is the reason to extend
this.

## Amendment (2026-12-12): pipelines, a failed run emits and every event carries its root

flows becomes a base for pipelines: small workflows joined by event kinds,
each one starting on a kind or a schedule, doing one job and emitting a
kind that other workflows start on. The owner chose to let a failure start
a workflow too, to let one run wait for several upstreams, and to show the
graph.

- **`emit_failed` sends the failure.** When a declared step fails for good,
  a step `_emit_failed` sends one event of the workflow's `emit_failed`
  kind, at level `error`, with the error and the failed step in its data,
  and then the run fails. A cancel, a suspension, a store fault and a
  changed shape send nothing. Each kind is fixed per workflow and per
  outcome; no kind comes from a run's data. The ring check follows `emit`
  and `emit_failed`.
- **Every emitted event carries `root`**: the `tags.root` of the event that
  started the run, else the run's own key. A workflow that starts on the
  same kind or schedule as a chain's first workflow gets that key, so its
  wakes by `tag = "root"` reach its run from any hop. "Wait for A and B" is
  wait steps and wakes; there is no join trigger.
- **No mid-run emit in flows.** A step that must post an event, or a third
  kind, runs `events emit` with a key that stays the same across tries.
- **The graph is read from the config.** `GET /api/state`, `flows status`
  and the status page show what starts each workflow, what it emits, and
  which workflows each kind starts or wakes. A kind that no workflow emits
  is a doctor note, never a failure: a producer outside flows may send it.

Consequences: a fan-in joins only runs that one event or one firing
began, and only when it starts on that same kind or schedule. An upstream
that never answers is covered by a wait's time limit, not by flows. A
producer outside flows that sets `tags.root` to anything but the event's
key breaks a fan-in: the first run passes that value on in place of its
key, and the fan-in's run, named by the key, is not found. An event a step
posts with `events emit` is out of the ring check's sight, so such a loop
is not refused at load.

## Amendment (2026-12-12): each step runs in its workflow's sandbox

A run step no longer runs with serve's access. It starts through `srt-run`
in a sandbox built from its workflow's `sandbox` and `grant` keys
(ADR-0063), and `sandbox = "off"` runs one workflow's steps without one.

- **The step contract changes with it.** A step gets serve's PATH back
  through `/usr/bin/env`, and serve's environment less
  `SRT_RUN_ALLOW_DOMAINS` and `SRT_RUN_LABEL`.
- **Strict loading covers it.** A grant the never-lists refuse, and a
  command in the home directory that no read of its workflow covers, are
  load errors, so serve stops at start.
- **Loopback stays unauthenticated.** A sandboxed step is a local process,
  so it may start, feed and cancel runs of any workflow, a more widely
  granted one too.

Consequences: each try costs a sandbox launch, and a step that worked
under serve's old sandbox may need a grant.

## Amendment (2026-12-12): a step may repeat until a field holds, or be skipped

A step that starts a job elsewhere needs a later step that polls until the
job is done, and a pipeline needs steps that run only on some results. The
owner chose a bounded repeat of one step and a skip on one field, and no
general control flow.

- **A run step may repeat.** `until = { field, equals }` runs it in rounds
  until the field holds, with `every` as the durable pause between rounds
  and `rounds`, 1 to 1000, as the cap. At the cap `at_cap` fails the run
  (the default) or goes on with the last result.
- **A step may be skipped.** `when` or `unless` (at most one per step)
  reads one field of an earlier step's result or of the run's input. A
  skipped step runs nothing, uses no try, and has the result
  `{"skipped":true}`, which a later condition reads like any other.
- **A condition is one field and one test.** The path is object keys, with
  no array index. Without `equals` the field must be there and be neither
  `null` nor `false`; with `equals` it must be the same JSON scalar, with
  no conversion. There is no and/or, no comparison, no pattern, no `else`,
  no goto and no repeat over several steps. A job that needs one of them
  is the reason to revisit this.
- **A step reports through a field of its JSON result, not its exit
  code.** An exit code keeps one meaning: 0 is a result, anything else a
  failed try. So a poll that cannot reach its server fails a try and is
  tried again, while a poll that reads "running" ends a round. One form
  serves `until`, `when` and `unless`, and a tool that prints JSON status
  needs no shell around it.
- **Each decision is saved, never worked out again.** Round n is the
  helper step `<name>#<n>`, followed by the sleep `<name>#<n>.pause`, since
  a helper name is used once per run; a condition is the step
  `_if.<name>`. Each saves its decision, so a replay reads it back, and a
  change to `until`, `every`, `rounds`, `at_cap` or a condition's values
  reaches only what has not run yet. `moon-kit/workflow` needs no change.
- **The shape sees whether a step has a repeat or a condition, not what
  they hold.** The kind is `run`, `wait` or `repeat`, with a `?` after it
  for a condition. Adding or removing either fails unfinished runs with
  the steps-changed error, since a finished step would run again or run
  out of order. A file with neither keeps the hash it had.

Consequences: a repeat keeps only its last round's result. Each round
adds about 200 bytes to the run file, so a repeat at the cap leaves about
200 KB there, while the state document stays small. A `limit` counts every try
of every round. A command that prints no JSON needs `sh -c` or `jq`
around it to drive a repeat or a condition.
