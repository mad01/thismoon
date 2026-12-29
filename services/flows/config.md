# flows configuration

flows reads two things: command-line flags with environment variables for
where it runs, and a config directory that declares what it runs. serve
reads the config directory once, when it starts. A change takes effect at
the next start of `flows serve`.

## Environment variables and flags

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

## Where config lives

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
| `events_url` | `$EVENTS_BASE_URL`, else `http://127.0.0.1:7430` | The events service whose feed starts and wakes runs, and where `emit` and `emit_failed` send. Must be an absolute `http` or `https` URL. |
| `prune_after` | `336h` (14 days) | How long a finished run is kept after its last change. Events older than this start and wake nothing. |
| `[limit]` | none | A limit on the tries of run steps across all workflows: `tries` per `per`. See [Limits](#limits). |

A span such as `prune_after`, `per`, `timeout` or a `backoff` entry is a
Go duration (`90s`, `10m`, `24h`) or whole days (`7d`), and must be above
zero. So there is no way to turn pruning off.

By default serve reads the events service on this machine. It only reads
the feed, from a cursor of its own. It writes to events only for a
workflow that sets `emit` or `emit_failed`.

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
on          = ["demo.built", "demo.retry.*"]  # event kinds that start a run
schedule    = { daily = "07:30" }             # and the clock starts one each day
workers     = 2                               # runs that advance at once
limit       = { tries = 20, per = "24h" }     # tries of this workflow's run steps
emit        = "demo.reviewed"                 # event sent when a run completes
emit_failed = "demo.failed"                   # event sent when a step fails for good

[workflow.demo.grant]                         # what its steps reach beyond the default
hosts  = ["api.example.com"]
reads  = ["~/bin"]
writes = ["~/demo/out"]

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
| `on` | none | Event kinds that start a run. An entry is an exact kind (`demo.built`) or a prefix with `.*` after it: `demo.*` matches `demo.built` and `demo.a.b`, not `demo`. A workflow with neither `on` nor `schedule` starts only by hand. |
| `schedule` | none | `{ every = "<span>" }` or `{ daily = "HH:MM" }`, with an optional `overlap`: the clock starts a run. See [Schedule keys](#schedule-keys). |
| `workers` | `1` | How many runs of this workflow advance at once. See [Workers](#workers). |
| `limit` | none | `{ tries = N, per = "<span>" }`: a cap on the tries of this workflow's run steps. See [Limits](#limits). |
| `emit` | none | An event kind. When a run completes, flows sends one event of this kind. See [Emitted events](#emitted-events). |
| `emit_failed` | none | An event kind. When a step of a run fails for good, flows sends one event of this kind, then fails the run. It may be the same kind as `emit`. See [Emitted events](#emitted-events). |
| `sandbox` | `"on"` | `"on"` or `"off"`: whether the steps run in a sandbox. See [Sandbox and grant keys](#sandbox-and-grant-keys). |
| `grant` | none | A table of `hosts`, `reads` and `writes` that the steps reach beyond the sandbox's default. See [Sandbox and grant keys](#sandbox-and-grant-keys). |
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
| `when` | both | none | `{ step, field, equals }` or `{ input, equals }`: the step runs only when this holds. See [Repeats and conditions](#repeats-and-conditions). |
| `unless` | both | none | The same form as `when`: the step is skipped when this holds. A step has `when` or `unless`, not both. |
| `until` | run | none | `{ field, equals }` on the step's own result: the step runs in rounds until this holds. Needs `every` and `rounds`. |
| `every` | run | none | With `until`: the pause between rounds, a span above zero. |
| `rounds` | run | none | With `until`: the cap, 1 to 1000 rounds. |
| `at_cap` | run | `"fail"` | With `until`: what the run does when the last round does not meet `until`, `"fail"` or `"continue"`. |

`tries`, `backoff`, `timeout`, `until`, `every`, `rounds` and `at_cap` on
a wait step are an error.

A wait step finishes when a value arrives: from a wake rule, `flows send`
or `POST /api/runs/{id}/values`. Its result is that value. A value sent
before the run reaches the step is kept until it gets there. When the time
limit passes first, the step's result is `{"timed_out":true}` and the run
goes on to the next step; it does not fail.

### Repeats and conditions

```toml
[[workflow.demo.step]]
name   = "poll"
run    = ["~/bin/demo-status"]                 # prints {"state":"running"} or {"state":"done","ok":true}
until  = { field = "state", equals = "done" }  # run again until this holds
every  = "1m"                                  # the pause between rounds
rounds = 30                                    # the cap
at_cap = "continue"                            # the default is "fail"

[[workflow.demo.step]]
name = "fetch"
run  = ["~/bin/demo-fetch"]
when = { step = "poll", field = "ok", equals = true }
```

**A step reports through a field of its JSON result, not its exit code.**
Exit codes keep the meaning they have for every run step: 0 is a result,
any other exit a failed try. So a poll that cannot reach its server fails
a try, and a poll that prints `{"state":"running"}` ends a round. A
command that prints no JSON needs `sh -c` or `jq` around it.

`until`, `when` and `unless` each test one field of one JSON document:

| Form | The document |
|---|---|
| `until = { field = "<path>", equals = <value> }` | the step's own result, each round |
| `when` or `unless` `= { step = "<name>", field = "<path>", equals = <value> }` | the result of an earlier step of the workflow |
| `when` or `unless` `= { input = "<path>", equals = <value> }` | the run's input, such as the event that started it |

- The document must be a JSON object. The path is object keys joined by
  `.`, such as `state` or `data.steps.check.ok`, with no array index. A
  missing key, or a value on the way that is not an object, means the
  condition does not hold.
- Without `equals`, the condition holds when the value is neither `null`
  nor `false`.
- With `equals`, a TOML string, integer, float or boolean, it holds when
  the value is the same JSON scalar: string to string, boolean to boolean,
  number to number. Nothing converts: `"1"` is not `1`, `0` is not
  `false`, and an object or an array equals nothing.

There is no and/or, no `<` or `>`, no pattern, no `else` and no jump to
another step. A repeat repeats one step.

A repeat runs the step once per round. When `until` holds, the step is
done and its result is that round's. When it does not hold and rounds are
left, the run sleeps for `every`, holding no worker, and then runs the
next round. `tries`, `backoff` and `timeout` apply to each round:
`FLOWS_TRY` counts the tries of the round, and `FLOWS_ROUND` is the round,
1 for the first. A step that does not repeat gets no `FLOWS_ROUND`. A
`limit` counts every try of every round.

While a repeat runs, the state document has `rounds`, such as
`"rounds": {"poll": 3}`: the rounds that have ended. It has no
`steps.poll` yet. That appears when the repeat ends, and holds the last
round's result; a round after which the repeat goes on keeps no result.

When round `rounds`, the cap, does not meet `until`, `at_cap` decides:

- `"fail"`: the step's result is the last round's, and the run fails with
  `step "poll" did not reach until in 30 rounds`.
- `"continue"`: the run goes on with the last round's result as the
  step's result. A later `when` on the same field tells the two ends
  apart, as `fetch` does above.

A round that runs out of tries fails the run, and the step gets no
result. The run's error names the round, as in `workflow: step "poll#2"
failed: exit code 3 ...`, while the `failed_step` of the
[`emit_failed` event](#emitted-events) names the declared step, `poll`.

**Each round saves its decision.** Round n is a hidden step of its own,
`poll#<n>`, followed by a durable pause, `poll#<n>.pause`. The round saves
whether the repeat goes on or ends, and how, so a restart of serve never
decides a round again. A change to `until`, `every`, `rounds` or `at_cap`
never fails a run under way; it reaches only the rounds not yet run. A
repeat that ended stays ended, a lowered `rounds` ends a repeat at its
next round, and a pause under way keeps its end.

Each round adds about 200 bytes to the run file,
`runs/<workflow>/<id>.json`, so a repeat at the cap of 1000 rounds leaves
a file of about 200 KB. The state document stays small: it keeps one
count per repeat and one result per step.

A step whose `when` does not hold, or whose `unless` holds, is skipped:
nothing runs, no try counts, and its result is `{"skipped":true}`. A wait
step can be skipped too; it then waits for nothing. flows decides the
condition once per run, in a hidden step `_if.<name>`, and keeps the
decision: a restart, or a change to what the condition tests, never
decides it again.

A later condition reads a skipped step's result like any other result.
`when = { step = "fetch", field = "skipped" }` holds when `fetch` was
skipped. A `when` on any other field of a skipped step does not hold, so a
skip carries forward. An `unless` on such a field does not hold either,
so its step runs.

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

In a sandboxed workflow, a command in the home directory outside
`~/code/bin` and the config dir needs its directory in `grant.reads`, and
so does the path a link to the command leads to. Without it the sandbox
would deny the step its own command, so the load refuses it.

### Wake keys

A wake sends events of one kind to a wait step of a run. The run is
`<workflow>.<value of the event's tag>`.

| Key | Meaning |
|---|---|
| `kind` | The event kind, matched exactly. A `.*` prefix is not allowed here. |
| `tag` | The event tag whose value is the run's key. `tag = "root"` names the run by its chain's root, which every event flows emits carries, so one run can wait for several upstreams. |
| `wait` | The name of a wait step of this workflow. |

The value the wait step gets is the whole event as the events service
serves it. [Pipelines](README.md#pipelines) in the README joins workflows
with `emit`, `on` and wakes by `root`, with a fan-in to copy.

### Schedule keys

`schedule` starts runs on the clock: `schedule = { every = "15m" }` or
`schedule = { daily = "07:30", overlap = "start" }`. It has exactly one of
`every` and `daily`. A workflow may have both `on` and `schedule`.

| Key | Default | Meaning |
|---|---|---|
| `every` | none | A span of whole minutes, at least `1m`. The firings are the multiples of the span since 1970-01-01 00:00 UTC: `15m` fires at :00, :15, :30 and :45 of each hour. |
| `daily` | none | `"HH:MM"` on a 24 hour clock, `"00:00"` to `"23:59"`, in the Mac's local zone as serve reads it when it starts. One firing per local date while the time and the zone stay the same. |
| `overlap` | `"wait"` | What a firing does while an earlier scheduled run of the workflow is unfinished: `"wait"` until that run ends, or `"start"` a run beside it, up to `workers` at once. |

A firing starts the run `<workflow>.at-YYYY-MM-DD-HHMMz`, named for the
firing's time in UTC, such as `demo.at-2026-12-12-0630z`. Its input is
`{"schedule": {"at": "2026-12-12T06:30:00Z", "spec": "daily 07:30"}}`:
`at` is the firing, not the start, so a late run can tell.

The run id names the firing's instant, not its date. So when the time
changes, the newest firing of the new time starts once at the next start
of serve, also on a date that already ran. A zone that changed by then
does the same.

flows keeps no schedule state on disk. Each look at the clock takes the
newest firing at or before now and starts it, unless a run with its id
exists, the firing is older than `prune_after`, or `overlap` is `"wait"`
and a scheduled run of the workflow is unfinished. So a firing missed
while the Mac slept or serve was down starts once, within about a minute
of the wake or the start, and older missed firings are dropped. A waiting
firing starts within a minute of the earlier run's end. flows never wakes
the Mac.

A `daily` time in the hour that daylight saving skips fires an hour off
that night; a time that occurs twice fires once. A start is not a try:
`limit` counts only the tries of the steps.

### Sandbox and grant keys

Each step runs in an srt sandbox built for its workflow, labelled
`flows.<workflow>`. With no `grant`, a step:

- reads `~/code/bin` and the config dir, and nothing else in the home
  directory; outside it, it reads what the user can;
- writes only the temp dirs, `/private/tmp` and `/private/var/folders`;
- connects to every port on loopback. So it can call every service on
  this machine, not only the events service and flows;
- listens on any port, on every interface;
- reaches no other host.

A step does not read or write the state dir. The `grant` table widens
this for every step of one workflow, and for no other workflow:

```toml
[workflow.demo.grant]
hosts  = ["api.example.com", "*.example.org", "example.net:8443"]
reads  = ["~/demo/config"]
writes = ["~/demo/out"]
```

| Key | Default | Meaning |
|---|---|---|
| `sandbox` | `"on"` | `"off"` runs the steps without a sandbox, with all the access of the user serve runs as. Use it for a step that needs the keychain or more hosts than you can name. The other workflows stay sandboxed. A `grant` table beside `"off"` is an error, even an empty one. |
| `grant.hosts` | none | Hosts a step may reach: `host`, `*.domain` or `host:port`. Any host also turns on the certificate checks a Go tool needs (trustd). A `*.domain` whose domain is a public suffix, where anyone may register a name, is an error: `*.com`, `*.co.uk`, `*.github.io`. |
| `grant.reads` | none | Paths a step may read: directories or files. |
| `grant.writes` | none | Paths a step may write. It may read them too. |

A path in `reads` or `writes` starts with `/` or `~/` and names one path:
no glob characters (`*?[]{}`), no `..` segment. A trailing slash is
dropped. The path must exist when serve starts. It must not be a link or
lie under one, since the sandbox checks the path a link leads to. The
error names that path, so the grant can name it instead. `/tmp` is a link
to `/private/tmp`.

Some paths no grant may reach. These rules guard against a step changing
what flows or the sandbox runs or trusts, but the list cannot be complete
(see the end of this section). They are not a list of secrets. Paths
compare without case, as the Mac's file system does, so `~/.SSH` is
`~/.ssh`. A path "reaches" a directory when it is that directory or a
parent of it, or, where the list says so, lies inside it.

Neither `reads` nor `writes` may hold:

- the home directory as a whole, or any parent of it;
- a path at or above `~/.config`, `~/.local` or `~/Library` (a path
  inside them may be read);
- a path at, above or inside `~/.ssh`.

`writes` may also not hold:

- a path at, above or inside `~/.config`, `~/.local`, `~/Library`,
  `~/.ssh` or `~/code/bin`;
- a path at, above or inside `~/Applications`, `/Applications` or
  `/Users/Shared`: apps there run outside any sandbox, and every account
  of the Mac shares `/Users/Shared`;
- a path at, above or inside the config dir, its `workflows/` dir, the
  state dir, the settings dir `<state>/sandbox`, or the directory a config
  file really lives in when it is a link;
- a path at, above or inside a directory on `PATH` (serve's, and
  `/usr/bin`, `/bin`, `/usr/sbin`, `/sbin`), or the directory a link in
  one of those leads to, counted as for the dot links below;
- a path at, above or inside `/opt/homebrew`, `/usr/local`, `/usr`,
  `/System`, `/Library` or `/etc`, on `PATH` or not: the tools steps run
  are there, with the libraries, modules and config they load;
- a path at, above or inside the install prefix of each of those
  directories outside the home directory. The prefix is the parent of a
  `bin` or `sbin` directory, and two levels up from any other
  (`libexec/gnubin`, `Contents/MacOS`). It goes no higher than the
  directory under `/` it lies in. So `/opt/tool/bin` on `PATH` closes all
  of `/opt/tool`;
- for an install prefix in the home directory, such as `~/code` for
  `~/code/bin`: a path at, above or inside its `etc`, `lib`, `libexec`,
  `pkg` or `share`. The rest of it stays open, so a grant may write
  `~/code/src/<repo>`;
- a path at or above the command of any step of any workflow, or the path
  a link to that command leads to;
- a path at or inside an entry of the home directory whose name starts
  with a dot, such as `~/.zshrc`, `~/.gitconfig` or `~/.cargo`;
- a path at, above or inside the directory a link among those dot
  entries leads to, down to three levels (`~/.gitconfig`,
  `~/.claude/settings.json`, `~/.config/git/config`). A dotfiles manager
  links these into its repo, so with `~/.gitconfig` a link to
  `~/dots/git/gitconfig`, `~/dots/git`, `~/dots` and `~/dots/git/sub` are
  all refused, and `~/dots/notes` is not. A link to a directory counts by
  that directory, a link to a file or a dangling link by the directory
  that holds its target. When that directory is the home directory or a
  parent of it, only the target itself is refused, at or above. A link
  that leads to another link counts each link on the way the same way,
  since a step that rewrites one changes where the chain ends. A relative
  target counts from the directory its link really lives in.

The load reads at most 10000 entries in one directory, and 50000 in all,
as it looks for those links, and follows at most 32 links in a row from
one link. Past any of these, it refuses every write grant and says which
cap it hit. Empty the largest directory, shorten the chain, or drop the
write grants. The load skips a directory it cannot read, so it does not
follow the links inside it.

`PATH` here is the `PATH` of the process that loads the config: serve's
for serve, the shell's for `flows doctor`. So doctor may refuse a write
that serve would take.

Every step writes the temp dirs, so flows' own files and the commands of
steps must lie outside them. When a workflow is sandboxed, the load
checks the config dir, its `workflows/` dir, the directory a config file
really lives in, the state dir and the settings dir `<state>/sandbox`.
It also checks the command of every step of every workflow, sandboxed or
not. It fails when one lies inside `/private/tmp` or
`/private/var/folders`, at its path or at the path its links lead to
(`/tmp` and `/var` are links there). The error names the dir or the
command: move the dir out, and keep commands in the config dir or a tool
dir. When every workflow has `sandbox = "off"`, the load makes neither
check, since no step is sandboxed. The load refuses the settings dir only
when it lies in a temp dir; serve also refuses to start when
`<state>/sandbox` is a link or not a directory.

The config dir is the trust boundary. Whoever can write it, or a file it
links to, decides what runs and what it reaches: your shell, your editor,
or an agent session with all your access. A write grant is trust in the
workflow that gets it, and you decide which workflow gets one.

Every port on loopback stays open to every step, and serve does not
authenticate calls on it. This is a known risk, taken on purpose
(`docs/adr/0063`), and it covers every service on this machine, not only
flows:

- A step of a tightly granted workflow can start a run of a widely
  granted one, with input it picks. It can also send a value to a wait,
  or cancel a run. Commands are fixed in the config, so a workflow with a
  wide grant must treat its input as untrusted data.
- A step can call any other local service, and so use what that service
  reaches: hosts, files or tools the step's own sandbox denies.
- A step can listen on any port, on every interface.

A later change may let a workflow name the local ports its steps reach.
Until then, run no local service a step must not call.

These rules refuse the known ways a write grant can change what later
runs. They cover tool dirs and their install prefixes, and flows' own
dirs. They also cover shell and tool settings and where their links
lead, the commands of steps, and commands in a dir every step writes.
They guard against
mistakes and cannot be complete: a tool may load code or settings from a
place no rule names. What a tool finds by its own rules stays yours to
keep out of a write grant. The load does not keep a write grant away
from these:

- A script a step passes as an argument, as in `["sh",
  "~/demo/job.sh"]`: a grant that can write its directory lets one step
  change what a later step runs. Keep scripts in the config dir, which no
  grant may write, and name the script as the command.
- Modules a tool finds by its environment or by a convention of its own,
  not beside a directory on `PATH`. Examples: a `GOPATH` whose `bin` is
  not on `PATH`, a `node_modules` that Node finds in a parent of a
  script's directory, a virtualenv a step activates. Most such
  directories in `~` start with a dot or lie in `~/Library`, which no
  grant may write. Grant the directory a step writes, never a parent of
  one of these.
- A link among the dot entries more than three levels down, or in a
  directory serve cannot read.

The machine-local layer `~/.config/srt/flows.<workflow>.local.json` still
widens a workflow's sandbox; put the need in the grant instead.

**What you see.** `flows status`, the status page and `GET /api/state`
show each workflow's sandbox: `default`, `granted` with the hosts, reads
and writes its grant adds, or `off`, which both mark as a warning. A step
that the sandbox denies fails its try:

- A denied path: "Operation not permitted" in the try's stderr, which
  starts with srt-run's line naming the label `flows.<workflow>`. Exit 126
  for a script it may not run.
- A denied host: a 403 from srt's proxy, in the tool's own error.

Each try's stderr is in the workflow's log, `logs/<workflow>.log` in the
state dir, and the sandbox ledger records the denial under the label
(`t-man logs flows --source sandbox` where the recipe runs serve).
`flows doctor` checks that the settings serve wrote match the config
(`grants-applied`) and that a sandbox starts (`sandbox-launches`).

### What a load refuses

Each error names the file, the workflow and the key, step or wake it is
about.

- In `config.toml`: an unknown key; an `events_url` that is not an absolute
  `http` or `https` URL; a `prune_after` that is not a span above zero; a
  `[limit]` with `tries` below 1 or a `per` that is not a span above zero.
- A workflow file that does not parse, and any key flows does not know,
  such as `timout` for `timeout`.
- A workflow name that does not match the rule, or a name declared in two
  files.
- `workers` below 0. (`0` means the default, 1.)
- A `schedule` with both `every` and `daily`, or neither; an `every` that
  is not a span of whole minutes of at least `1m`; a `daily` that is not
  `"HH:MM"` from `"00:00"` to `"23:59"`; an `overlap` other than `"wait"`
  or `"start"`.
- A `schedule` whose firings come further apart than `prune_after`: an
  `every` longer than it, or a `daily` with a `prune_after` below `24h`.
  The newest firing would outlive its pruned run, so a clock set back
  would start it again. The error names the file, the workflow, the span
  and `prune_after`.
- An `on` entry, an `emit` or an `emit_failed` that is not an event kind.
- A workflow that starts itself: its `emit` or `emit_failed` matches one of
  its own `on` entries, so each run would start the next.
- Workflows that start each other in a ring: `a` emits a kind that starts
  `b`, and `b` emits one that starts `a`. Both `emit` and `emit_failed`
  count, since a failed run starts the next as surely as a completed one; a
  wake starts no run, so it makes no ring. The error names each hop.
- A workflow with no steps; a step with no name, a bad name, a name that
  starts with `_`, or a name an earlier step uses.
- A step with both `run` and `wait`, or neither.
- A run step with an empty `run`; a command that is a relative path with a
  slash; a bare command name not on serve's `PATH`; `tries` below 1; a
  `backoff` or `timeout` that is not a span above zero.
- A wait step with `tries`, `backoff`, `timeout`, `until`, `every`,
  `rounds` or `at_cap`, or a `wait` that is neither a span nor `"0"`.
- A step with both `when` and `unless`. A `when` or `unless` with neither
  `step` nor `input`, or both; with both `input` and `field`; or whose
  `step` is not an earlier step of the workflow.
- An `until` with `step` or `input`, or without `every` or `rounds`;
  `every`, `rounds` or `at_cap` without `until`; an `every` that is not a
  span above zero; `rounds` outside 1 to 1000; an `at_cap` other than
  `"fail"` or `"continue"`.
- In `when`, `unless` or `until`: no path, or a path with an empty key or
  an array index; an `equals` that is not a string, an integer, a finite
  float or a boolean; a key other than `step`, `input`, `field` and
  `equals`.
- A wake whose `kind` is not an event kind, whose `wait` names no wait step
  of the workflow, or that has no `tag`.
- A `sandbox` other than `"on"` or `"off"`; `"off"` beside a `grant`
  table, even an empty one.
- A `grant.hosts` entry that is a bare `*` or `*:port`, the literal
  `via SRT_RUN_ALLOW_DOMAINS`, a wildcard over a top-level domain such as
  `*.com`, a port outside 1 to 65535, or anything else that is not `host`,
  `*.domain` or `host:port`.
- A `grant.reads` or `grant.writes` path that does not start with `/` or
  `~/`; that holds a glob character, a `..` segment, a control character,
  a quote or a backslash; that does not exist; that is a link or lies under
  one; or that reaches a path no grant may reach (see
  [Sandbox and grant keys](#sandbox-and-grant-keys)).
- A run step of a sandboxed workflow whose command, or the path a link to
  it leads to, lies in the home directory where no read of its workflow
  covers it: `~/code/bin`, the config dir, `grant.reads` or
  `grant.writes`.

## The step contract

A run step runs its command once per try. What the command gets:

| Input | Value |
|---|---|
| argv | `run`, with a leading `~` in each element expanded. There is no shell, so a pipe or a `$VAR` in an element is passed as it is. For shell syntax, run `["sh", "-c", "..."]`. |
| Working directory | The home directory of the user serve runs as. |
| Sandbox | The sandbox of its workflow: the command starts as `srt-run <state>/sandbox/flows.<workflow>.json /usr/bin/env PATH=<serve's PATH> <argv>`. With `sandbox = "off"`, the argv runs as it is. See [Sandbox and grant keys](#sandbox-and-grant-keys). |
| Environment | serve's own, less `SRT_RUN_ALLOW_DOMAINS` and `SRT_RUN_LABEL` (srt-run would widen the sandbox with them), with `PWD` set to the home directory, plus `FLOWS_RUN` (the run id, such as `demo.build-42`), `FLOWS_STEP` (the step name), `FLOWS_TRY` (the number of this try, 1 for the first) and, for a step with `until`, `FLOWS_ROUND` (the round, 1 for the first). srt-run adds variables of its own, such as `SRT_RUN`. |
| PATH | serve's own. srt-run puts its own directories in front, so `/usr/bin/env` gives the step serve's PATH back. A grant never changes it. |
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
| `input` | The run's input: the whole event that started it, the `--input` of `flows start`, the firing of a [schedule](#schedule-keys), or `null`. |
| `steps` | The result of each declared step that has finished, by name. A repeat's result appears when the repeat ends. |
| `rounds` | Only in a run with a repeat: the rounds each repeat has ended so far, by step name, such as `{"poll": 3}`. See [Repeats and conditions](#repeats-and-conditions). |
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
| `tags` | `workflow=<name>`, `run=<run id>`, `root=<root>` |
| `data` | `{"run": ..., "workflow": ..., "steps": {...}}`, plus `"rounds": {...}` once a repeat of the run has run a round |

`root` is the `tags.root` of the event that started the run, else the
run's own key, so every event of one chain carries the key of the run that
began it. A wake with `tag = "root"` finds a fan-in's run by it on any hop.

`data` leaves out the run's input. `rounds` is the state document's: how
many rounds each repeat ran, by step name. When the step results would
make `data` larger than 256 KiB, `steps` is left out and
`"steps_left_out": true` is set; `rounds` stays, and `flows get <run>`
shows the results.

A workflow with `emit_failed` set posts one event when a step of a run
fails for good, such as a run step that used all its tries. A step of its
own, `_emit_failed`, posts it, and then the run fails with the step's
error. The event is the completed one with these fields changed:

| Field | Value |
|---|---|
| `level` | `error` |
| `title` | `<run id> failed` |
| `kind` | the workflow's `emit_failed` |
| `data` | as above, plus `"error"` (the step's error) and `"failed_step"` (its name) |

A cancelled run emits nothing, and neither does a run that fails because
its steps changed (see [Changing a workflow](#changing-a-workflow)). Nor
does a run whose own `_emit` fails for good, such as on a refusal from
events: it ends failed with no `emit_failed` event, which only a failed
declared step sends. Each
kind is fixed per workflow and per outcome; no kind comes from a run's
data.

Each emit step, `_emit` or `_emit_failed`, is tried for about three days,
the pause growing from 10 seconds to 15 minutes, so the run stays
unfinished while events is down. A refusal that a retry cannot change (a 4xx other than 408
or 429) fails the run at once. The events service keeps one event per
source and key, so a retried emit is still one event.

The key is the run id, so a run started by an emitted event has the first
run's id in its own. When `demo` emits for `demo.build-42`, a workflow
`notify` that starts on that kind runs as `notify.demo.build-42`. A run id
longer than 128 characters is not started (`bad_id` in the skip counts).

## Changing a workflow

**Let runs finish, or cancel them, before you change a workflow's steps.**
A run records the shape of its steps when it first advances: the kind and
name of each step, in order. The kind is `run`, `wait` or `repeat` (a run
step with `until`), with a `?` after it for a step with `when` or
`unless`, so a workflow's shape reads like `run:start,repeat:poll,run?:fetch`.
Then serve may advance the run under steps that differ: a step added,
removed, renamed or moved, or a run step made a wait step. A repeat or a
condition added to a step, or taken off it, is such a difference too.
The run then fails at once,
before it runs a command, with the error `the steps of workflow <name>
changed since this run started (was ...; now ...); start it again`. A run
that has not advanced yet takes the new steps.

A change to a step's `run`, `tries`, `backoff`, `timeout` or `wait` length
alone is no change to the steps. Nor is a change to the values of a
repeat (`until`, `every`, `rounds`, `at_cap`) or of a condition (its
`step`, `input`, `field` or `equals`, or `when` made `unless`): the shape
sees only that a step has one. Each round and each condition saves its
decision, so such a change reaches only what has not run yet (see
[Repeats and conditions](#repeats-and-conditions)). Nor is a change to
`on`, `schedule`, `workers`, `limit`, `emit`, `emit_failed`, the wakes,
`sandbox` or `grant`. Runs under way pick it up at the next start of
serve. A changed `schedule` time starts the newest firing of the new
time once then, also on a date that already ran (see
[Schedule keys](#schedule-keys)).

Before you restart serve with new steps, run `flows doctor`: its
`steps-unchanged` check lists the unfinished runs that would fail.

Removing a workflow from the config leaves its runs on disk under
`runs/<workflow>/`, and nothing runs them. `flows doctor` fails its
`run-dirs-declared` check until you declare the workflow again or remove
the directory by hand.

## Check a config

`flows doctor` loads the config the next serve would load, with no serve
running: read its `config-loads` line, which lists every error, grant
refusals among them. Its `grants-applied` line says whether the running
serve took the grants on disk; a restart applies them. It looks
up a bare command name on the `PATH` of the shell that runs it, which may
hold more than serve's. So a pass there does not prove that serve finds the
command. `recipes/flows/CLAUDE.md` gives the PATH the recipe hands serve
and the `env PATH=... flows doctor` line that checks with it. A running
serve keeps the config it started with until you restart it.

## Example

`~/.config/flows/workflows/disk.toml`, which looks at the disk each morning:

```toml
[workflow.disk]
schedule = { daily = "07:30" }

[[workflow.disk.step]]
name = "usage"
run  = ["df", "-h", "/"]
```

[A first workflow](README.md#a-first-workflow) in the README goes further:
a workflow file, a step script, and one run from start to the event it
emits.
