# flows, local service that runs declared workflows

Go CLI and HTTP server. flows runs workflows declared in config files:
durable runs of commands and named waits, started by events from the
events service's feed, on top of `kit/workflow`. One `flows serve` owns the
state directory; every other command is an HTTP client of it. The shape
(config-declared steps that are commands, one engine per workflow, a feed
reader with its own cursor, strict loading) is `docs/adr/0062`.

## Module layout

```
flows/
  cmd/flows/           - entrypoint; exit code from cli.ExitCode (75 for a wait to ask again)
  internal/
    cli/               - cobra: root (shared flags), serve, start, send, cancel, get,
                         list, wait, status, doctor, docs, version
    config/            - Load and every load error; ring.go refuses workflows that
                         start each other
    flow/              - flow.New: one workflow as a workflow.Func; command.go is the
                         step contract (runCommand)
    app/               - App: engines, tick loops, dispatch, emit, prune, hub, wait, state
    app/apptest/       - a clock tests move by hand
    feed/              - feed.Reader and cursor.json
    limit/             - Limiter and limits.json
    server/            - routes, guard (Host and Origin), index.html status page
    client/            - HTTP client for the CLI
    atomicfile/        - temp-and-rename writes and temp cleanup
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
- **Names that start with `_` are flows' own steps**: `_shape` records the
  step shape, `_emit` sends the completed run's event. A declared step may
  not use `_`, and the limiter's gate skips these names.
- **Replay from the top.** `flow.New` runs again on every advance; code
  between steps must have no side effects, and the steps' names and order
  must not change during a run. A run whose recorded shape differs from
  the declared one fails before any step (`docs/adr/0062`).
- **The feed handler repeats safely.** The cursor is saved only after a
  whole page is handled, so a page can be handled twice. A start of a run
  that exists starts nothing; a wake sends the same value again.
- **Two boundaries match.** The dispatcher skips an event older than
  `prune_after`, and prune removes a finished run last changed before
  `now - prune_after`, on the same clock. Change both or neither: a pruned
  run must not be started again by its own event.
- **The limiter saves before it grants.** A try is counted in
  `limits.json` before it runs; a failed save holds the try.
- **emit reads kit/notify's error text.** `refusedPrefix` in
  `app/emit.go` parses the status out of `notify.Send`'s error;
  `TestRefusedStatusReadsNotifySend` pins it.

## Defaults

- Port 7434 (`--port`, env `FLOWS_PORT`), bound to 127.0.0.1 only.
- State: `--state-dir`, env `FLOWS_STATE_DIR`, else `$XDG_STATE_HOME/flows`,
  else `~/.local/state/flows` (`kit/confdir`).
- Config: `--config`, else `$XDG_CONFIG_HOME/flows`, else `~/.config/flows`.
- `events_url` from `config.toml`, else `EVENTS_BASE_URL`, else
  `http://127.0.0.1:7430` (`kit/notify`).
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

- `README.md`: what it is, a first workflow, the CLI, the HTTP API, the
  security model, the status page.
- `config.md`: flags, `config.toml`, every workflow key and load error, the
  step contract, workers, limits, emitted events, changing a workflow.
- `architecture.md`: packages, data flow, the event feed, the state
  directory.
- `operating.md`: embedded in the binary and printed by `flows docs`;
  runtime behaviour, doctor checks, failure modes. It is a template
  rendered with `flows.Facts()`: `TestOperatingDocRenders` and
  `TestDocsRenders` fail on a placeholder that does not render.
- `why.md`: why the service exists and why this shape.
- Recipe: `recipes/flows/recipe.toml` (+ `recipes/flows/CLAUDE.md`: the
  sandbox a step runs in, the opt-out, serve's PATH).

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
- **Steps inherit serve's sandbox.** `recipes/flows/` runs serve under srt
  with the `spec.access` in `service-info.yaml`, and every step is its
  child. A grant added for serve is a grant for every step; a change there
  re-renders `recipes/flows/flows.srt.json` (`make sandbox-settings`) and
  updates the step list in `recipes/flows/CLAUDE.md`. A machine whose owner
  creates `~/.config/flows/unsandboxed` runs serve without srt.
- **Version probe.** `GET /version` and `flows version -o json` both
  return the shared four-key object from `github.com/mad01/thismoon/buildinfo`;
  plain `flows version` stays a bare token.
