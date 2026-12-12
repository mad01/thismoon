# operating flows

flows runs declared workflows: durable runs of commands and named waits,
started by events or on a schedule. One `{{.Bin}} serve` process runs them
and answers a JSON API; every other command is a client of that API, so
serve must be running for it.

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
an event only for a workflow with `emit` (a run completed) or
`emit_failed` (a step failed for good). An event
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
step when it first advances; the kind is `run`, `wait` or `repeat`, with
a `?` for a step with `when` or `unless`. Steps differ when one is
added, removed, renamed or moved, a run step is made a wait, or a repeat
or condition is added or taken off. Under steps that differ, the run's
next advance fails it with "the steps of workflow X changed since this
run started" before it runs a command.
A change to a step's command, tries, backoff, timeout or wait length
alone is no change, and neither is a change to the values of a repeat
(`until`, `every`, `rounds`, `at_cap`) or of a condition. `{{.Bin}}
doctor` lists the runs that would fail.

### the step environment

A run step runs its argv with no shell, in the home directory, in a process
group of its own, inside its workflow's sandbox (below). Its environment is
serve's less SRT_RUN_ALLOW_DOMAINS and SRT_RUN_LABEL, plus FLOWS_RUN (the
run id), FLOWS_STEP and FLOWS_TRY (1 for the first try). In a repeat,
FLOWS_TRY counts the tries of the round, and FLOWS_ROUND says which round
it is (1 for the first); no other step gets FLOWS_ROUND. Its PATH is
serve's, inside the sandbox too. Its stdin is the state document: `run`,
`workflow`, `input`, `steps` (each finished step's result), `rounds` (in
a run with a repeat) and `shape`.

Its command is an absolute path, a `~/` path, or a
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
once: one cut short by a stop runs again on the next start. Each try's
stderr also goes to the workflow's log, `logs/<workflow>.log` in the state
directory.

### the sandbox of a step

serve runs outside srt. It starts each step of a sandboxed workflow as
`srt-run <state>/sandbox/flows.<workflow>.json /usr/bin/env PATH=<serve's
PATH> <argv>`, under settings it renders from that workflow's `sandbox`
and `grant` keys and writes at every start. The label `flows.<workflow>`
is on the settings and on every denial. With no grant a step can:

- run tools from `~/code/bin` and from the directories outside the home
  directory, and scripts kept in the config directory;
- read `~/code/bin`, the config directory and files outside the home
  directory;
- write the temp dirs (`$TMPDIR`);
- connect to every port on loopback, so to every service on this
  machine, the events service and flows among them, and listen on any
  port.

It cannot read anything else under `~`, write anywhere else (the config
and state directories included), or reach a host off the machine. A
workflow's `grant` adds `hosts`, `reads` and `writes` for its own steps.
`sandbox = "off"` runs one workflow's steps with all the access of the
user serve runs as; `{{.Bin}} status` and the status page warn of it. The
config directory is the trust boundary: whoever can write it decides what
steps reach, so it and the state directory must lie outside the temp
dirs. A step can still start, feed or cancel runs of any workflow over
loopback, since serve authenticates nothing there. It can also call any
other local service, which may reach hosts or files the step cannot.
This risk is accepted (`docs/adr/0063` at the repo root).

serve stops at start, and says why, when it runs under srt itself
(SRT_RUN in its environment), when a workflow is sandboxed and `srt-run`
is not an executable on its PATH, or when it cannot write a settings file.

The recipe gives serve, and so every step, the PATH
`~/code/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin`,
inside a sandbox and outside it. `{{.Bin}} doctor` from a shell resolves
bare names on the shell's PATH. To check the config with serve's, run
`env PATH="$HOME/code/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin" {{.Bin}} doctor`.

### limits

`[limit]` in `config.toml` caps the tries of run steps of all workflows,
and a workflow's `limit` its own, each as tries per a fixed window that
opens at the first counted try. A try that would pass a limit is held: the
run waits with `held` set to the reason and `wake_at` at the window's end,
and uses up no try. The counts live in `limits.json`.

### schedules

A workflow with `schedule` starts runs on the clock: `{ every = "15m" }`
(whole minutes, on a grid from 1970-01-01 00:00 UTC) or
`{ daily = "07:30" }` (the Mac's zone as serve read it on start). A firing
starts the run `<workflow>.at-YYYY-MM-DD-HHMMz`, named for its time in
UTC, with the input `{"schedule": {"at": "<firing, UTC>", "spec": "every
15m"}}`. serve keeps no schedule state on disk: the run ids are the state.

The scheduler looks at each firing and at least once a minute, and each
look reads the wall clock. flows never wakes the Mac. A firing missed while
the Mac slept or serve was down starts once, within about a minute of the
wake or the start; older missed firings are dropped. A firing older than
`prune_after` never starts. A start is not a try: `limit` counts only the
steps.

`overlap = "wait"`, the default: a firing waits while an earlier scheduled
run of the workflow is unfinished, held ones included, and starts within a
minute of that run's end. When the next firing comes first, it takes the
waiting one's place, and the older one counts as dropped. `"start"` runs
them side by side, up to `workers`.

`{{.Bin}} status` shows the next firing under NEXT, and a line for each
schedule whose newest firing has no run, with why. `{{.Bin}} status -o
json` has `workflows[].schedule`: `spec`, `overlap`, `next`, `last` (the
newest firing at the last look), `run` (its run id), `skipped` (`waiting`
or `too_old`), `blocked_by` (the run it waits for), `dropped`,
`dropped_since_start` and `error`. `dropped` counts the firings that
waited and never started since serve started, and `dropped_since_start`
the same since a firing last started.

### pipelines

flows is a workflow engine to build on, and it reacts to events. Watchers
and tools post events with a kind. A small workflow starts on a kind or a
schedule, does one job, and emits a kind that other workflows start on.
So one workflow can have many producers upstream and many consumers
downstream, and a new reaction is one file, with no code change in flows.

- `emit` sends one event when a run completes, and `emit_failed` one when
  a step fails for good (all its tries used). A cancelled run sends
  nothing, and a run whose own `_emit` fails for good ends failed with no
  `emit_failed` event. The event has source `flows`, the run id as its
  key, and the tags `workflow`, `run` and `root`.
- `root` is the key of the run that began the chain: the `tags.root` of
  the event that started the run, else the run's own key. A workflow that
  starts on the same kind, or the same schedule, as the first workflow of
  a chain gets that key too, so a wake with `tag = "root"` reaches its run
  from any hop of the chain. That is how one run waits for two upstreams:
  a wait step per upstream, and a wake per kind it may send.
- A load refuses a workflow that starts itself, and a ring of workflows
  that start each other, through `emit` or `emit_failed`.
- A step or an agent may post an event itself with `events emit --source
  <source> --kind <kind> --key <key>`. Use a source of its own, not
  `flows`, and a key that stays the same when the step runs again, such as
  `$FLOWS_RUN`: a step runs at least once, and the events service keeps one
  event per source and key, so a repeat starts nothing new. The ring check
  cannot see such an event.

`{{.Bin}} status` prints the pipeline as a second table: per workflow,
what starts it (STARTS ON), the kinds it emits (EMITS), and the workflows
each kind starts or wakes (STARTS NEXT). `{{.Bin}} status -o json` has, per
workflow, `starts_on` (`kinds`, `schedule`), `wakes_on`, `emits`
(`completed`, `failed`) and `consumers` (`kind`, `workflow`, and `via`:
`on` or `wake`).

### repeats and conditions

A run step with `until` runs in rounds until a field of its JSON result
holds: `every` is the pause between rounds, `rounds` the cap and `at_cap`
what happens there. Round n is the hidden step `<name>#<n>`, and the
durable pause after it `<name>#<n>.pause`. Each round saves whether the
repeat goes on or ends, so a restart never decides a round again, and a
change to `until`, `every`, `rounds` or `at_cap` reaches only the rounds
not yet run.

Between rounds, `{{.Bin}} get <id>` shows the run `waiting`, with
`wake_at` at the end of the pause and no `wait` or `held`. Its output has
`rounds`, the rounds that have ended, such as `"rounds": {"poll": 3}`,
and no `steps.poll`: that appears when the repeat ends and holds the last
round's result. The run file keeps an entry for every round and every
pause (`jq '.steps | keys' {{.StorePath}}/runs/<workflow>/<id>.json`). It
grows about 200 bytes per round, about 200 KB at the cap of 1000 rounds,
while the state document stays small. The log names a round's tries by
the round, `poll#3`.

A step with `when` or `unless` first saves whether it runs, in the hidden
step `_if.<name>`, so that too is decided once. A skipped step runs
nothing, counts no try, and has the result `{"skipped":true}`, which a
later condition reads like any other result.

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
  held by a limit, the next firing of its schedule (NEXT), the limit used,
  and its sandbox (SANDBOX: `default`, `granted` or `OFF`). A line under
  the table names each schedule whose newest firing has no run, and why;
  one lists what each grant adds; one warns of each workflow whose sandbox
  is off. When a workflow starts on a kind or a schedule, wakes on a kind
  or emits one, a second table shows the pipeline: STARTS ON, EMITS and
  STARTS NEXT, one item per line. `-o json` adds the skip counts, the last
  prune pass, each schedule's state and each workflow's pipeline and
  sandbox fields.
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
- `sandbox/flows.<workflow>.json`: the srt settings of each sandboxed
  workflow, owner only, written at every start; serve removes any other
  file there. No step reads or writes the state directory.
- `logs/<workflow>.log`: each try of the workflow's run steps adds one
  block when it ends: a start line, a `| ` line per line of stderr, and an
  end line with the exit and how long it took. Each line starts with the
  time in UTC, the run id, the step (`<step>#<round>` in a repeat) and the
  try. A block keeps the last
  1 MiB of the try's stderr. At 10 MiB the file moves to
  `<workflow>.log.1`, in place of the one there. Only the owner can read
  them. Follow one with `tail -F {{.StorePath}}/logs/<workflow>.log`.
  Prune never removes a log.

Once an hour, and once after the feed catch-up at start, serve removes the
finished runs whose last change is older than `prune_after` (default 14
days). An event or a firing older than `prune_after` starts and wakes
nothing, so a pruned run is not started again by its own event or firing.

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
- `schedules-on-time`: the newest firing of each schedule has its run, or
  a reason it has none: it waits for an earlier run, or is older than
  `prune_after`. It fails when the scheduler has not looked since serve
  started, when a firing is over 2 minutes past with no look, or when the
  last look could not start the run. It also fails when a firing waits
  for a run that has made a firing drop since a firing last started; drops
  before that start do not count. A note when no workflow has a schedule.
- `grants-applied`: each file in `sandbox/` is byte for byte the settings
  the config on disk renders for a sandboxed workflow, and no other file
  is there. It fails when serve has not started since a grant, a
  `sandbox` key or a workflow changed: restart serve. A note when no
  workflow is sandboxed.
- `sandbox-launches`: `srt-run` is an executable on the PATH of the shell
  that runs doctor, and starts `/usr/bin/true` the way serve starts a
  step. It uses the settings file of the first sandboxed workflow that has
  one in `sandbox/`, `/usr/bin/env PATH=<that PATH>`, the home directory
  and a step's env. It fails when it is missing or the launch fails: run
  the line it prints by hand, from the home directory. A note when the
  config does not load, when no workflow is sandboxed, or when serve has
  written no settings for one yet.
- `no-stale-marker`: the config directory holds no `unsandboxed` file. An
  older flows ran every step outside the sandbox while that file was
  there; nothing reads it now. Put `sandbox = "off"` on each workflow
  that needs all your access, restart serve, then remove the file.
- `kinds-have-producers`: a note, never a failure: each kind a workflow
  starts or wakes on that no workflow in the config emits, with the
  workflows that listen for it. A producer outside flows (a watcher, a
  hook, an agent with `events emit`) must send each. It reads the config
  only. A note when no workflow starts or wakes on a kind.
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
A wake with `tag = "root"` reaches only a run whose key is the chain's
root: its workflow must start on the same kind, or the same schedule, as
the first workflow of the chain.

A workflow downstream never starts: `{{.Bin}} status` shows in STARTS NEXT
which workflows each emitted kind reaches, and `kinds-have-producers` in
`{{.Bin}} doctor` names each kind that no workflow emits. A step's stderr is
in `logs/<workflow>.log`.

The feed is not read, and the log says the cursor cannot be read:
`cursor.json` is damaged. Fix it, or remove it to start at the head of the
feed (events already there are skipped), and restart serve.

`feed-healthy` reports a gap: events dropped events serve had not read
yet, so the runs they would have started or woken are missing and cannot
be read again. Check by hand what should have run, and start those runs
with `flows start`. The gap shows until serve restarts.

A scheduled firing did not start: `{{.Bin}} status` says why on the line
under the table. "waits for X": overlap is `"wait"` and the run X has not
ended; see it with `{{.Bin}} get X`, and cancel it if it hangs. "older than
prune_after": the firing is too old to start; the next one starts. "did
not start": the scheduler could not read or start the run; serve's log
has the cause, and it tries again each minute. No line and a NEXT in the
past: the scheduler has not looked since. Just after a wake, give it a
minute; else restart serve, and its first look starts the newest missed
firing once. A firing never wakes the Mac.

A run waits with `held: ...`: a limit window is full. It runs when the
window ends (`wake_at`, and `flows status` shows when the limit resets).
To let it run sooner, raise the limit and restart serve.

A run waits with a `wake_at` and no `wait` or `held`: a step failed a try
and waits for the next one, a wait step's time limit is running, or a
repeat pauses between rounds (its output has `rounds`). The failed try's
error is not in the API until the step fails for good; the run file shows
the tries: `jq .steps {{.StorePath}}/runs/<workflow>/<id>.json`.

`step "poll" did not reach until in 30 rounds`: a repeat with `at_cap =
"fail"` used all its rounds, and the last result did not meet `until`.
That result is the step's: `{{.Bin}} get <id> | jq .output.steps.poll`.
When the field never takes the value, check `until` against what the
command prints: the path, and the type of `equals` (`"1"` is not `1`).
When the job is only slow, raise `rounds` (at most 1000) or `every`,
restart serve, and start the run again under a new key; for a schedule,
the next firing takes the new values. To go on at the cap instead, set
`at_cap = "continue"` and put a `when` on the steps that need the job
done.

`workflow: step "poll#3" failed: ...`: round 3 of the repeat `poll` used
all its tries, and the run failed with no result for `poll`. The
`failed_step` of an `emit_failed` event names `poll`. The round's stderr
is in `logs/<workflow>.log`, under `poll#3`.

A run of a workflow with `emit` stays unfinished after its last step, or
one with `emit_failed` after a step failed for good: the event is not sent
yet, because events is down or restarting. It is tried
for about three days. Check `events-reachable`. A refusal such as 400 fails
the run with the events service's message.

A step failed with "Operation not permitted" (exit 126 for a script):
its workflow's sandbox refused a read, write or run. The try's stderr, in
`logs/<workflow>.log`, starts with srt-run's line naming the label
`flows.<workflow>`, and `t-man logs flows --source sandbox` names the path
under that label. A 403 from a proxy in a tool's error is a host the grant
does not name. Add the path or host to the workflow's `grant`, or move the
file into a directory it reads, and restart serve. `{{.Bin}} status` shows
what each grant adds.

serve stops at start with "serve runs under srt": its registration still
starts it through `srt-run`. Register `flows serve` bare (`ralph up` with
the current recipe). "is sandboxed, and srt-run is not an executable on
serve's PATH": add the directory that holds `srt-run` to serve's PATH, or
set `sandbox = "off"` on that workflow. "write its sandbox settings": the
state directory is not writable.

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
