# flows, local service that runs declared workflows

Go CLI and HTTP server. flows runs workflows declared in config files:
durable runs of commands and named waits, started by events from the
events service's feed or by a schedule, on top of `moon-kit/workflow`. One
`flows serve` owns the state directory; every other command is an HTTP
client of it. The shape (config-declared steps that are commands, one
engine per workflow, a feed reader with its own cursor, a scheduler that
reads the wall clock, strict loading) is `docs/adr/0062`.

## Module layout

```
flows/
  cmd/flows/           - entrypoint; exit code from cli.ExitCode (75 for a wait to ask again)
  internal/
    cli/               - cobra: root (shared flags), serve, start, send, cancel, get,
                         list, wait, status, doctor, docs, version
    config/            - Load and every load error; graph.go is the pipeline graph
                         (who starts and wakes whom), ring.go refuses workflows
                         that start each other, grant.go the sandbox and grant
                         keys, the never-lists and the settings render
    flow/              - flow.New: one workflow as a workflow.Func, with repeats and
                         skips; command.go is the step contract (runCommand)
    cond/              - the condition of until, when and unless: Holds, and the
                         load checks
    app/               - App: engines, tick loops, dispatch, scheduler, emit, prune, hub,
                         wait, state; sandbox.go writes each workflow's settings
                         and finds srt-run
    app/apptest/       - a clock tests move by hand
    schedule/          - pure time math of a schedule: Latest, Next, Key
    feed/              - feed.Reader and cursor.json
    limit/             - Limiter and limits.json
    server/            - routes, guard (Host and Origin), index.html status page
    client/            - HTTP client for the CLI
    atomicfile/        - temp-and-rename writes and temp cleanup
  examples/
    session-recap/     - a workflow pair on belt-ledger.session-end, its step script,
                         and a test that loads it with config.Load and runs the steps
  embed.go             - package flows: operating doc, Facts, default port and state dir
  operating.md         - agent-facing operating doc, printed by `flows docs`
  Makefile             - part of module github.com/mad01/thismoon (no own go.mod)
```

## Invariants

- **One writer.** serve takes `serve.lock` in the state directory before it
  reads anything there, and holds it until it returns. A second serve fails
  at once. Every route asks the app; the CLI never opens the store
  (`docs/adr/0037`).
- **One Engine per workflow**, over `runs/<workflow>/`, with that
  workflow's `Workers` (`docs/adr/0062`). The run id is
  `<workflow>.<key>`, and the part before the first dot picks the engine,
  so a workflow name has no dot.
- **flows adds hidden steps of its own.** `_shape` records the step
  shape, `_emit` sends the completed run's event, `_emit_failed` the event
  of a run whose declared step failed for good, and `_if.<name>` saves
  whether a step with `when` or `unless` runs. Round n of a repeat is the
  step `<name>#<n>`, and the pause after it `<name>#<n>.pause`. A declared
  step name may not start with `_` or hold `#`, and the limiter's gate
  skips the `_` names; a round's tries count under the round's name.
- **A round's decision and a skip are saved, never worked out again.**
  Each round saves whether the repeat goes on or how it ended, under the
  repeat's values as they were then, and `_if.<name>` saves the
  condition's answer. A replay reads them back, so a change to `until`,
  `every`, `rounds`, `at_cap` or a condition's values reaches only what
  has not run yet and fails no run. Deciding again on replay would run a
  finished step again or skip one that ran (`docs/adr/0062`).
- **Every emitted event carries `root`**: the input event's `tags.root`,
  else the run's own key (`rootOf` in `app/emit.go`). A wake by
  `tag = "root"` finds a fan-in's run by it on any hop, so a change there
  breaks every pipeline that waits for several upstreams (`docs/adr/0062`).
- **Replay from the top.** `flow.New` runs again on every advance; code
  between steps must have no side effects, and the steps' names and order
  must not change during a run. A run whose recorded shape differs from
  the declared one fails before any step (`docs/adr/0062`). The shape is
  each step's kind (`run`, `wait`, `repeat`), a `?` when it has a
  condition, and its name; a file with neither repeat nor condition keeps
  the hash it had before both.
- **The feed handler repeats safely.** The cursor is saved only after a
  whole page is handled, so a page can be handled twice. A start of a run
  that exists starts nothing; a wake sends the same value again.
- **Two boundaries match.** The dispatcher skips an event older than
  `prune_after`, the scheduler a firing older than it, and prune removes a
  finished run last changed before `now - prune_after`, on the same clock.
  Change all or none: a pruned run must not be started again by its own
  event or firing.
- **The scheduler decides from the wall clock on each look**, never from
  how long its wait took, and looks at least every `app.ScheduleLook`. A
  firing's run id, `<workflow>.at-<UTC instant>`, is all the schedule
  state there is: nothing is saved, and the same firing starts nothing
  twice, across a restart too. flows never wakes the Mac
  (`docs/adr/0062`).
- **serve stays outside srt; each step runs in its workflow's sandbox.**
  A sandboxed step starts as `srt-run <state>/sandbox/flows.<workflow>.json
  /usr/bin/env PATH=<serve's PATH> <argv>`. No step may run outside the
  sandbox its workflow declares, so serve stops at start in four cases. It
  runs under srt (`SRT_RUN` in its env), srt-run is not on its PATH, its
  settings dir is a link or not a directory, or it cannot write a
  settings file. The never-lists in `config/grant.go` refuse the known ways a
  grant reaches what flows or the sandbox runs or trusts; they cannot be
  complete. Loosen one only with a change to the record (`docs/adr/0063`).
- **The limiter saves before it grants.** A try is counted in
  `limits.json` before it runs; a failed save holds the try.
- **emit reads moon-kit/notify's error text.** `refusedPrefix` in
  `app/emit.go` parses the status out of `notify.Send`'s error;
  `TestRefusedStatusReadsNotifySend` pins it.

## Defaults

- Port 7434 (`--port`, env `FLOWS_PORT`), bound to 127.0.0.1 only.
- State: `--state-dir`, env `FLOWS_STATE_DIR`, else `$XDG_STATE_HOME/flows`,
  else `~/.local/state/flows` (`moon-kit/confdir`).
- Config: `--config`, else `$XDG_CONFIG_HOME/flows`, else `~/.config/flows`.
- `events_url` from `config.toml`, else `EVENTS_BASE_URL`, else
  `http://127.0.0.1:7430` (`moon-kit/notify`).
- Step defaults in `config/config.go`: 3 tries, backoff 10s then 1m, a
  30m timeout; `workers` 1; `prune_after` 336h.

## Build / install / test

```bash
make build    # ./flows binary (build metadata via ldflags, from ../../buildinfo.mk)
make install  # build + cp to ~/code/bin/flows + codesign
make test     # go test ./...  (hermetic: t.TempDir, never touches real $HOME)
make lint     # golangci-lint run ./...
```

Tests that need an events service use `services/events/eventstest`.

## Docs

- `README.md`: what it is and what it is for, a first workflow, a timed
  job (sleep, overlap, where flows is worse than a launchd job), a
  pipeline (fan-in by `root`, posting an event from a step). Then poll
  until done and run a step only when, one file with a schedule, a grant,
  a repeat and a condition. Then a pointer to the hook example, the CLI,
  the HTTP API, the security model and the status page.
- `examples/session-recap/README.md`: a workflow that starts on a Claude
  Code hook event, what it sends to a model, and the guards that keep the
  model call from starting another run. Its test fails when a load rule
  or the step contract changes under it.
- `config.md`: flags, `config.toml`, every workflow key and load error,
  repeats and conditions, the step contract, workers, limits, emitted
  events, changing a workflow (the shape rule).
- `architecture.md`: packages, data flow, the event feed, the state
  directory.
- `operating.md`: embedded in the binary and printed by `flows docs`;
  runtime behaviour, doctor checks, failure modes. It is a template
  rendered with `flows.Facts()`: `TestOperatingDocRenders` and
  `TestDocsRenders` fail on a placeholder that does not render.
- `why.md`: why the service exists and why this shape.
- Recipe: `recipes/flows/recipe.toml` (+ `recipes/flows/CLAUDE.md`: what
  a step can do in its sandbox, what serve can do, serve's PATH).

A change to a key, a default, a load error, a route or a doctor check
changes the doc that lists it in the same change.

## Gotchas

- **The config is read on start only.** A changed workflow needs a restart
  of serve; `flows doctor` reads the config from disk, so it can disagree
  with the running serve.
- **A bare command name resolves on the caller's PATH.** `config.Load`
  looks it up with the PATH of the process that calls it: serve's for
  serve, the shell's for doctor.
- **The doctor check list is pinned** by `TestDoctorChecks`. A check that
  asks serve skips when serve does not answer, and one that needs the
  config skips when it does not load.
- **A step's sandbox comes from its workflow, not from serve.** serve's
  `spec.access` is `sandbox: none`, and no settings file ships for flows.
  What a step reaches is the default in `config/grant.go` plus its
  workflow's `grant`; a change to the default changes every sandboxed
  workflow, `config.md` ("Sandbox and grant keys") and the step list in
  `recipes/flows/CLAUDE.md`. Tests start steps through a stand-in
  `srt-run` on a temp PATH, or set `SandboxOff`; CI has no real one.
- **A sandboxed step can still drive flows, and every other local
  service.** Loopback stays open on every port and serve authenticates
  nothing there, so a step may start, feed or cancel a run of any
  workflow, and may call any service that listens on this machine
  (`docs/adr/0063`).
- **Version probe.** `GET /version` and `flows version -o json` both
  return the shared four-key object from `github.com/mad01/moon-kit/buildinfo`;
  plain `flows version` stays a bare token.
