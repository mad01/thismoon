# ADR-0062: flows runs workflows declared in config, one engine each, started by the events feed

**Date:** 2026-12-12
**Status:** Accepted

**Scope:** `services/flows`: the config, the workflow function, the app,
the feed reader and the HTTP server. Builds on ADR-0060 (`kit/workflow`)
and ADR-0061 (the events feed). ADR-0037 holds for its store.

## Context

`kit/workflow` runs durable workflows written as Go functions. The events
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
