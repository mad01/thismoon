# flows

A Go CLI and local web service that runs declared workflows: durable runs
of commands and named waits, started by events. You declare a workflow in a
file under `~/.config/flows/workflows/`. An event of a kind it names starts
a run, and each step runs a command or waits for a value. Finished steps
survive a restart. serve listens on `http://localhost:7434/`.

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
- A workflow with `emit` sends one event when a run completes, so one
  workflow can start another.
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
`flows serve` as a t-man agent on port 7434, inside the srt sandbox. Every
step inherits that sandbox: it runs tools from `~/code/bin` and the
directories outside the home directory, reads the config, writes only the
state directory and the temp dirs, and reaches loopback only.
[`recipes/flows/CLAUDE.md`](../../recipes/flows/CLAUDE.md) lists what a step
can and cannot do there, and how the owner of a machine runs serve outside
it. Without the recipe, run `flows serve` in a terminal or under a
supervisor of your own. serve logs to stderr and stops on Ctrl-C or
SIGTERM.

## A first workflow

This walks one run through a workflow that checks a build when an event
says it is done, waits for an approval, then writes a summary. It needs the
events service running on its default port, and `jq`.

1. The check step, a script that reads the state document on stdin and
   prints its result. It lives in the config directory, which the recipe's
   sandbox lets a step read and run from:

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
| `flows status [-o json]` | Where serve is in the feed, the limits, and per workflow the runs pending, running, waiting and held. |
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
`wake_at` (when it is due on a time: a retry, a wait limit or a limit
window), or `held` (why a limit holds it). `error` says why a run failed or
was cancelled. `output` is the state document: the input and each finished
step's result.

## HTTP API

| Route | Answers |
|---|---|
| `POST /api/runs` | Body `{"workflow", "key", "input"}`. 201 `{"id", "created": true}`; 200 with `"created": false` when the run exists; 400 for a key that makes no valid run id; 404 for an unknown workflow. |
| `GET /api/runs` | `?workflow=&status=&prefix=&limit=`. 200 with an array of runs, oldest first; 400 for a bad status or limit; 404 for an unknown workflow. |
| `GET /api/runs/{id}` | 200 with the run; 400 for a bad id; 404 when there is no such run. |
| `POST /api/runs/{id}/values` | Body `{"name", "value"}`. 204; 400 when `name` is no wait step of the workflow (the error lists them); 404; 409 when the run has finished. |
| `POST /api/runs/{id}/cancel` | Body `{"reason"}`, or an empty body that still has the JSON content type. 204, also for a run already cancelled; 404; 409 for a completed or failed run. |
| `GET /api/wait` | `?id=&prefix=&for=&timeout=`, `id` and `prefix` repeatable, `timeout` a Go duration up to `30m` (the default). 200 `{"reason", "run"}`; 400 for a bad selection, such as a `for` that is no wait step of the selected workflows; 404 for an id with no run, or an id or prefix of no declared workflow; 503 when serve shut down or the client left. |
| `GET /api/state` | 200 with the feed, prune and limit state and per-workflow counts. |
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

Steps run as the user that runs serve, with serve's environment. So anyone
who can write the config directory can run commands as that user at
serve's next start. Under the recipe, steps also run inside serve's srt
sandbox, which cannot write the config directory and reaches no host off
the machine.

## Status page

`http://localhost:7434/` is read-only: it has no buttons or forms. It reads
`/api/state` every 5 seconds and the run lists every 30 seconds, or at once
when a count moves, and stops while the tab is hidden. It shows:

- the feed (last read, a gap, an error), the global limit, the skip counts
  and the last prune pass;
- per workflow: workers and the runs pending, running, waiting and held,
  with the limit used and when it resets;
- runs that need a look: failed runs, held runs and runs waiting on a wait
  step, up to 20, each with its error and output;
- the 10 most recently finished runs.

When serve does not answer, the page says so and keeps the last data it
got.

## Where things live

- Config: `~/.config/flows/config.toml` and `~/.config/flows/workflows/*.toml`
- State: `~/.local/state/flows/` (`runs/<workflow>/<id>.json`, `limits.json`,
  `cursor.json`, `serve.lock`); see [`architecture.md`](architecture.md)
- Binary: `~/code/bin/flows`
- Sandbox settings (recipe): `~/.config/srt/flows.json`
- Web and API: `http://localhost:7434/`

## Develop

```bash
make test    # go test ./...  (hermetic: t.TempDir, never the real home)
make lint    # golangci-lint run ./...
make build   # ./flows
```

[`CLAUDE.md`](CLAUDE.md) is the guide for changing the code.

## Docs

- [config](config.md): flags, `config.toml`, workflow files, the step
  contract, workers, limits, emitted events, changing a workflow
- [architecture](architecture.md): packages, data flow, the state
  directory, the event feed
- [operating](operating.md): runtime behaviour, doctor checks, failure
  modes, first moves (also printed by `flows docs`)
- [why](why.md): why this service exists and why it has this shape
