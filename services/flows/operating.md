# operating flows

flows runs declared workflows: durable runs of commands and named waits,
started by events. One `{{.Bin}} serve` process runs them and answers a
JSON API; every other command is a client of that API, so serve must be
running for it.

## how it runs

`{{.Bin}} serve` listens on 127.0.0.1 only (default {{.BaseURL}}; `--port`
or FLOWS_PORT for another port). It loads every workflow under the config
directory, `~/.config/flows` by default (`--config`): `config.toml` and
the `workflows/*.toml` files. It reads the config only on start, and a
config with any error stops it with every error printed. serve logs to
stderr: one line per request, and each feed, tick or prune fault once
until it changes.

A run's id is `<workflow>.<key>`. A run moves through pending, running and
waiting (on a wait step, a retry pause, a wait limit or a limit that holds
it) to completed, failed or cancelled. Each workflow has its own engine
and its own `workers`: at most that many of its runs advance at once, and a
run that waits holds no worker.

Events start runs. serve follows the events service's feed (`events_url`
in `config.toml`, else EVENTS_BASE_URL, else http://127.0.0.1:7430) with a
cursor it saves in its state directory. It only reads the feed; it writes
an event only for a workflow with `emit`, when a run completes. An event
whose kind matches a workflow's `on` starts the run
`<workflow>.<event key>`, or `<workflow>.<event id>` when it has no key.
The event is the run's input, and a run with that id that exists stays as
it is. A `wake`
sends an event to a wait step of the run named by one of its tags. On
start, serve reads the feed to its head before it advances any run.

Who may drive it: any process on this machine. No request is
authenticated; that is the model. A web page in a browser may not: serve
refuses a Host that is not `localhost`, `127.0.0.1` or `[::1]` with its
own port (403), a request from another origin that changes state (403),
and a body that is not `Content-Type: application/json` (415). The CLI and
curl pass.

Change a workflow's steps only when it has no unfinished runs: let them
finish, or cancel them, first. A run records the kind and name of each
step when it first advances. Under steps that differ (one added, removed,
renamed or moved, or a run step made a wait), its next advance fails it
with "the steps of workflow X changed since this run started" before it
runs a command. A change to a step's command, tries,
backoff, timeout or wait length alone is no change. `{{.Bin}} doctor`
lists the runs that would fail.

### the step environment

A run step runs its argv with no shell, in the home directory, in a process
group of its own. Its environment is serve's plus FLOWS_RUN (the run id),
FLOWS_STEP and FLOWS_TRY (1 for the first try). Its stdin is the state
document: `run`, `workflow`, `input`, `steps` (each finished step's
result) and `shape`. Its command is an absolute path, a `~/` path, or a
bare name that serve looks up on its PATH when it loads the config. A name
not found there stops serve, and a relative path with a slash in it is
refused. A launcher such as launchd starts serve with a short PATH, often
`/usr/bin:/bin:/usr/sbin:/sbin`: give it a longer one, or absolute paths in
the steps.

Exit 0 makes stdout the step's result (JSON stays JSON, other text becomes
a string). Stdout over 64 KB fails the step with no further try. Any other
exit, or the timeout (default 30m), fails the try; after the last try the
run fails with the exit code and the end of stderr. A timeout, a cancel or
serve stopping kills the step's process group; a child that leaves that
group (`setsid`, a daemon) is not killed with it. A step runs at least
once: one cut short by a stop runs again on the next start.

### the sandbox under the recipe

Where the thismoon `flows` recipe runs serve, as the t-man agent `flows`,
serve runs inside srt with `~/.config/srt/flows.json`, and every step
inherits that sandbox. A step can:

- run tools from `~/code/bin` and from the directories outside the home
  directory, and scripts kept under `~/.config/flows/`;
- read `~/code/bin`, `~/.config/flows`, the state directory and files
  outside the home directory;
- write the state directory and the temp dirs (`$TMPDIR`);
- connect to loopback ports, the events service among them.

It cannot read anything else under `~` (`~/.ssh`, `~/bin`, code checkouts),
write anywhere else (the config directory included), reach a host off the
machine (srt's proxy answers 403), or run a tool that only mise provides.
A refused read, write or run fails the try with "Operation not permitted",
and `t-man logs flows --source sandbox` shows the denial. The owner of a
machine can run serve outside the sandbox: create
`~/.config/flows/unsandboxed`, then `ralph up`. Steps then run with the
user's full access.

The recipe gives serve, and so every step, the PATH
`~/code/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin`,
inside the sandbox and outside it. `{{.Bin}} doctor` from a shell resolves
bare names on the shell's PATH. To check the config with serve's, run
`env PATH="$HOME/code/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin" {{.Bin}} doctor`.

### limits

`[limit]` in `config.toml` caps the tries of run steps of all workflows,
and a workflow's `limit` its own, each as tries per a fixed window that
opens at the first counted try. A try that would pass a limit is held: the
run waits with `held` set to the reason and `wake_at` at the window's end,
and uses up no try. The counts live in `limits.json`.

## commands

All of them take `--port` to reach a serve on another port.

- `{{.Bin}} start <workflow> <key> [--input <json>|-]`: start a run and
  print its id on stdout, nothing else. A run that exists already is left as
  it is: start prints its id, says so on stderr and exits 0. No input is null.
- `{{.Bin}} send <id> <name> [<json>|-]`: send a value to the wait step
  `name` of a run; no value sends `true`. A name that is not a wait step of
  the run's workflow is refused. A value sent before the run waits there is
  kept until it does. Prints nothing.
- `{{.Bin}} cancel <id> [--reason <text>]`: cancel a run; its running step
  is killed. Prints nothing.
- `{{.Bin}} get <id>`: the run as JSON: status, the wait it waits on, when
  it is due (`wake_at`), why a limit holds it (`held`), its error, and its
  output (the state document so far).
- `{{.Bin}} list [--workflow w] [--status s] [--prefix p] [--limit n] [-o json]`:
  runs oldest first, as a table or a JSON array.
- `{{.Bin}} wait [<id>...] [--prefix p]... [--for name] [--timeout 30m]`:
  hold until a selected run waits on the wait step `name` (any wait step
  without `--for`), or a run selected by id has finished, and print
  `{"reason": "waiting" | "finished" | "timeout", "run": {...}}`. The
  timeout is at most 30m, which is also the default; `0s` looks once. An
  id must name a run that exists, finished or not, else wait fails at
  once; a prefix also selects runs that start during the wait.
- `{{.Bin}} status [-o json]`: where serve stands in the events feed, the
  global limit, and per workflow the runs pending, running, waiting and
  held by a limit, with the limit used. `-o json` adds the skip counts and
  the last prune pass.
- `{{.Bin}} doctor`, `{{.Bin}} docs`, `{{.Bin}} version`.

Exit codes of `wait`:

- 0: serve answered, also on a timeout. Read `.reason`.
- 1: an error, such as a bad selection, or a run or workflow that does not
  exist. The message is on stderr.
- 75: serve shut down during the wait, or was not reachable (stopped,
  starting again, or crashed). Run the same wait again.

A script loops while the exit code is 0 or 75, and must take seeing the
same run twice: a serve that crashes after it answers and before the
script's send answers the same again.

Every other command exits 0 on success and 1 on an error, with the message
on stderr.

## use from a shell script

```sh
id=$(flows start demo k1 --input '{"n":1}') || exit 1
while :; do
  out=$(flows wait "$id" --for ack --timeout 25m)
  case $? in
    0) ;;
    75) sleep 5; continue ;;      # serve shut down or not up: ask again
    *) exit 1 ;;
  esac
  case $(printf '%s' "$out" | jq -r .reason) in
    waiting) break ;;             # the run waits on ack
    finished) exit 1 ;;           # the run ended before it got to ack
  esac                            # timeout: wait again
done
flows send "$id" ack '{"approved":true}'
flows wait "$id" --timeout 5m | jq -r .run.status
```

## where state lives

serve creates its state directory on start: {{.StorePath}} by default, or
`$XDG_STATE_HOME/flows` when that variable holds an absolute path. Set
FLOWS_STATE_DIR or `--state-dir` to use another directory. serve is the
only process that writes it:

- `serve.lock`: held while serve runs, so a second serve on the same
  directory stops at once and names it.
- `runs/<workflow>/<id>.json`: one file per run, with each step's state.
- `limits.json`: the limit windows and their counts.
- `cursor.json`: `{"after":"<event id>"}`, how far the feed is handled. With
  no file, serve starts at the head of the feed and skips older events.

Once an hour, and once after the feed catch-up at start, serve removes the
finished runs whose last change is older than `prune_after` (default 14
days). An event older than `prune_after` starts and wakes nothing, so a
pruned run is not started again by its own event.

## doctor checks

`{{.Bin}} doctor` prints one line per check, `ok` or `FAIL` with the cause,
and exits 1 when any fails. A check that cannot run prints `ok` with a
note in parentheses saying why.

- `service-reachable`: serve answers `GET /version` on `--port`.
- `store-readable`: the state directory opens.
- `version-skew`: the running serve came from the same commit as this
  binary.
- `config-loads`: the config the next serve would load loads; every error
  is listed. serve reads the config only on start. A bare command name is
  looked up on the PATH of the shell that runs doctor, which may hold more
  than serve's.
- `events-reachable`: `events_url` answers `GET /healthz` with 200 within
  3s.
- `feed-healthy`: serve read the feed in the last 2 minutes, its last read
  did not fail, and the feed reported no gap since serve started.
- `run-dirs-declared`: every `runs/<workflow>` directory belongs to a
  declared workflow.
- `steps-unchanged`: no running or waiting run started with other steps
  than its workflow declares now.
- `last-prune`: a note, never a failure: when the last prune pass ran and
  what it removed, refused and failed to remove.

## failure modes

Connection refused, or "flows serve not reachable": serve is not running,
or it listens on another port. Start it with `flows serve`, and give the
command the same `--port` (or FLOWS_PORT) that serve got.

serve stops at start with "load config": fix each error it lists. "is not
on the PATH" names the PATH serve searched: start serve with that tool on
its PATH, or give the step an absolute path. "limit: decode
.../limits.json": the counts file is damaged; serve will not start rather
than reset a cap. Fix the JSON, or remove the file to reset the counts.

"another flows serve holds the state dir": a serve runs already on that
directory. Use it, stop it, or give this one another `--state-dir`.

"unknown workflow": no file under the config directory declares it, or
serve has not been restarted since it was added.

"not found: run X" from `get` or `wait`: no run has that id; it never
started, or was pruned once it finished. Start it, or wait by `--prefix`
for a run that starts later. A 409 "run finished" from `send` or `cancel`:
the run has completed, failed or been cancelled.

An event started no run: check the kind against `on`. An entry is exact,
or a prefix with `.*`, which does not match the bare prefix. Then run
`{{.Bin}} status -o json`. `feed.after` and `feed.read_at` show whether the
feed moves past the event, and `feed.error` why a read fails.
`feed.skipped` counts what was left out: `exists` (a run with that id
exists), `bad_id` (the id would pass 128 characters or hold a character a
run id cannot), `too_old` (older than `prune_after`). A serve that started
with no `cursor.json` began at the head of the feed, so it never reads the
events stored before that start.

A wake did nothing: the wake's `kind` must equal the event's kind. The
skip counts say why: `no_tag` (the event lacks the wake's tag), `not_found`
(no run `<workflow>.<tag value>`), `finished` (the run has ended), `bad_id`.

The feed is not read, and the log says the cursor cannot be read:
`cursor.json` is damaged. Fix it, or remove it to start at the head of the
feed (events already there are skipped), and restart serve.

`feed-healthy` reports a gap: events dropped events serve had not read
yet, so the runs they would have started or woken are missing and cannot
be read again. Check by hand what should have run, and start those runs
with `flows start`. The gap shows until serve restarts.

A run waits with `held: ...`: a limit window is full. It runs when the
window ends (`wake_at`, and `flows status` shows when the limit resets).
To let it run sooner, raise the limit and restart serve.

A run waits with a `wake_at` and no `wait` or `held`: a step failed a try
and waits for the next one, or a wait step's time limit is running. The
failed try's error is not in the API until the step fails for good; the
run file shows the tries: `jq .steps {{.StorePath}}/runs/<workflow>/<id>.json`.

A run of a workflow with `emit` stays unfinished after its last step: the
event is not sent yet, because events is down or restarting. It is tried
for about three days. Check `events-reachable`. A refusal such as 400 fails
the run with the events service's message.

A step failed with "Operation not permitted" (exit 126 for a script):
the sandbox refused a read, write or run outside what it grants. Move the
file into a granted directory, give the step another path, or widen this
machine with `~/.config/srt/flows.local.json`; `t-man logs flows --source
sandbox` names the path.

A step failed with "stdout is more than 64 KB": put large output in a file
and print its path. "exited, but a process it started held its output open
for 5s": a background process kept stdout or stderr open; redirect its
output or detach it.

"the steps of workflow X changed since this run started": the run started
under other steps. Start it again under a new key, or put the old steps
back to let it finish.

`run-dirs-declared` fails: a workflow was removed from the config, and its
runs stay on disk with nothing to run them. Declare it again, or remove the
directory by hand.

"store not readable": the state directory does not exist yet, or this user
cannot open it. serve creates it on start, so a store failure next to a
reachable service means the two resolved different directories: compare
FLOWS_STATE_DIR and XDG_STATE_HOME in both environments.

A 403 that names the Host: the request used a name other than localhost,
127.0.0.1 or [::1], or another port. A 415: the request body lacks
`Content-Type: application/json`, also an empty body to `/cancel`.

## version skew

`{{.Bin}} version -o json` reports the build of the binary on PATH. `GET
{{.BaseURL}}/version` reports the build the running serve process came from.
When the `commit` values differ, an old process is still serving after an
upgrade: restart serve and compare again. `{{.Bin}} doctor` runs this
comparison as its version-skew check.

## first moves

1. `flows doctor`: serve, store, version skew, config, events and the feed in one pass
2. If serve is unreachable: start `flows serve`, then run `flows doctor` again
3. `flows status`, then `flows list --status waiting` to see what runs wait on
4. `flows get <id>` for one run's status, error and step results
5. On version skew: restart serve, then `flows doctor` again
