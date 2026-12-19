# `flows` recipe

Builds and installs the `flows` CLI and web service and registers
`flows serve` as a launchd user agent via t-man. serve runs outside the srt
sandbox and starts each workflow step in a sandbox of its own, built from
that step's workflow. Source lives in this repo: `services/flows/` (see
`services/flows/CLAUDE.md`).

This recipe is consumed remotely: a machine's ralph config declares a
`[[recipe_sources]]` stanza pointing at this repo (source name `thismoon`), and
ralph merges the recipe with the identity `thismoon/flows`. The package
`working_dir` therefore names the source cache
(`~/.config/ralph/sources/thismoon/services/flows`), not a dev checkout.

## What this recipe does

- `wave = 0`: builds `~/code/bin/flows` like the other Go tools.
- **`packages.flows.service`**: restarts the agent only when the installed
  binary's content changed (ralph hashes `install_paths`). The `t-man status`
  guard skips the restart on first install (before registration).
- **`hooks.builds.flows_service`**: `t-man add --name flows --path <PATH>
  --extra-log sandbox=… -- ~/code/bin/flows serve --port 7434 --state-dir
  ~/.local/state/flows --config ~/.config/flows`. No `srt-run` in front:
  serve refuses to start under it. Idempotent; `run = "always"` self-heals
  if the agent was removed. Guarded on t-man being on PATH. It depends on
  `builds.srtspec_chmod_srt_run` and `packages.srtspec`, since serve starts
  sandboxed steps through `~/code/bin/srt-run`.
- **`hooks.builds.flows_old_settings_link`**: removes
  `~/.config/srt/flows.json` while it is a link to the settings file this
  recipe shipped when serve ran under srt. Anything else at that path stays.
- **`pre_uninstall`**: removes the t-man agent before cleanup deletes the binary.
- **`flows-service-test.sh`** (`make test-recipes`): runs both hooks
  against a scratch HOME and a stand-in t-man. It checks the registration
  names no `srt-run`, that the recipe holds no marker file logic and links
  no srt settings, and which files the old-link hook removes.

serve starts with no config at all: a missing `~/.config/flows` means no
workflows, and serve then only follows the events feed.

## What a step can do

serve writes each sandboxed workflow's srt settings to
`~/.local/state/flows/sandbox/flows.<workflow>.json` at every start and runs
each step through `srt-run` with that file. The label, which the ledger
and the banners show, is `flows.<workflow>`. Keys and refusals:
`services/flows/config.md`, "Sandbox and grant keys".

With no `grant`, a step can:

- run tools from `~/code/bin` and from any directory outside the home
  directory: `/opt/homebrew/bin`, `/usr/local/bin`, `/usr/bin`, `/bin`.
- run a script kept under `~/.config/flows/`, such as
  `~/.config/flows/bin/check`. The sandbox reads that directory and never
  writes it, so no step can change a script or a workflow.
- read `~/code/bin`, `~/.config/flows` and files outside the home
  directory.
- write the temp dirs (`/private/tmp`, `/private/var/folders`, where
  `$TMPDIR` points).
- connect to loopback: events on 7430, flows itself on 7434, any other local
  port.

It cannot:

- read anything else under `~`: `~/.ssh`, `~/.gitconfig`, code checkouts,
  and flows' own state dir. It fails with "Operation not permitted", also
  when it tries to run a script from there.
- write anywhere else, `~/.config/flows` and the state dir included.
- reach a host off the machine. srt's proxy refuses every host (curl
  reports a 403).
- run a tool that only mise provides. The mise shims and installs sit
  under `~`, and serve's PATH leaves them out, so serve stops at load on
  such a name.

A `[workflow.<name>.grant]` table widens this for every step of that one
workflow: `hosts` it may reach, `reads` and `writes` under `~`. A command
under `~` outside `~/code/bin` and the config dir needs its directory in
`reads`, or the load refuses it. The load also refuses a grant that would
let a step write the config dir, the state dir, a directory on serve's
PATH or a step's command. So no step can change what serve runs.

`sandbox = "off"` on a workflow runs its steps without a sandbox, with the
user's full access: every file the user can read (keys and tokens
included), writes anywhere, any host. The other workflows stay sandboxed.
Use it for a step that needs the keychain or more hosts than you can name.

Some tools read a file under `~` when they start and carry on when they
cannot: `jq` looks for `~/.jq`, `curl` reads `~/Library/Preferences`. The
step works, but each such read is a denial, and sandbox-watch raises a
banner for it. To silence one on a machine, add a line such as
`^flows\.demo · jq\([0-9]+\) · file-read-data · /Users/[^/]+$` to
`~/.config/sandbox-watch/ignore.conf` (`recipes/speak/CLAUDE.md`).
`t-man logs flows --source sandbox` shows the denial ledger; grep it for
`flows.<workflow>`.

## What serve can do

serve has the user's full access: it reads every file the user can, writes
anywhere the user can, and may reach any host. No sandbox contains a bug in
serve. What stands in for one:

- serve listens on `127.0.0.1` only.
- It refuses every request whose Host is not a loopback name with its
  port, and a request from another origin that changes state, so a web
  page cannot drive it.
- The load refuses any grant that lets a step change the config, the
  state, the policy files or a command serve runs.

serve does not authenticate calls on loopback. So a step of one workflow
can start a run of a wider one with input it picks, send a value to a wait
or cancel a run. Whoever can write `~/.config/flows`, or a file it links
to, decides what runs and what it reaches.

## The PATH serve gets

serve runs with the PATH
`~/code/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin`,
which t-man's `--path` sets:

- `~/code/bin` holds `srt-run`, which serve looks up on this PATH when it
  starts, and the fleet's CLIs (`events`, `flows`).
- Homebrew, `/usr/local/bin` and the system dirs hold the other tools a
  step runs; a sandboxed step may run tools from them.
- The mise shims dir is left out. A sandboxed step cannot read it, so a
  bare name found there would fail. `srt-run` finds srt and its runtime
  through the shims on its own.

serve resolves a bare command name in a step once, when it starts, on that
PATH. Every step gets the same PATH. Inside srt it comes through
`/usr/bin/env PATH=...`, since `srt-run` would put the mise shims in front.

`flows doctor` run from a shell checks the config with the shell's PATH, so
its `config-loads` check can pass for a tool that serve does not find. To
check with serve's PATH:

```sh
env PATH="$HOME/code/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin" flows doctor
```

When serve stops on a name it did not find, `t-man logs flows --stderr`
shows the load error with the PATH it searched. Give such a step an
absolute path in a directory its sandbox reads.

## A first workflow

One step that prints the run's state document. `cat` is in `/bin`, so it
runs in the default sandbox.

```sh
mkdir -p ~/.config/flows/workflows
cat > ~/.config/flows/workflows/demo.toml <<'EOF'
[workflow.demo]
on = ["demo.ping"]

[[workflow.demo.step]]
name = "hello"
run  = ["cat"]
EOF
t-man restart flows     # serve reads the config only when it starts
flows doctor            # config-loads, events-reachable, feed-healthy
```

Start a run by hand, then by an event:

```sh
flows start demo k1                       # prints demo.k1
flows get demo.k1 | jq '{status, steps: .output.steps}'
events emit --source demo --title ping --kind demo.ping --key k2
flows list --workflow demo                # demo.k1 and demo.k2, completed
```

On its first start serve begins at the head of the feed and skips older
events, so emit once `flows doctor` passes `feed-healthy`.

What to look at: `flows status` (where serve is in the feed, runs per
workflow), the page at `http://localhost:7434/`, `flows doctor`, and
`t-man logs flows --stderr` for load errors. A step that fails with
"Operation not permitted" hit its sandbox: see above.

## Coming from serve under srt

Until this change serve itself ran under `srt-run` with
`~/.config/srt/flows.json`, and every step inherited that one sandbox. A
marker file `~/.config/flows/unsandboxed` turned it off for the whole
machine. `ralph up` re-registers serve outside srt and removes the old
settings link. Nothing reads the marker or `~/.config/srt/flows.local.json`
now: give each workflow that needs more a `grant`, or `sandbox = "off"`,
then delete them. `docs/upgrade-notes/flows-steps-sandboxed.yaml` has the
steps.

## What stays in the consuming repo (private overlay)

Machine-specific wiring is deliberately not here:

- the `[[recipe_sources]]` stanza itself (each machine picks its pin). The
  recipe is on wherever the source is; to keep it off a machine, set
  `[recipes_config.overrides."thismoon/flows"]` with `enable = false`.
- the `flows.this` route: `recipes/d-man/routes.toml` (`flows` → 7434):

  ```toml
  [[route]]
  name = "flows"
  port = 7434
  ```

- the workflows under `~/.config/flows/`, with their grants.
- `depends_on = ["packages.t_man"]` references the package key of the t-man
  recipe, which ships from its own repo (mad01/t-man): the merged config
  must load the `t-man` recipe source for validation to pass.

On hosts without d-man the page is at `http://localhost:7434/`; the
`flows.this` route only applies where d-man runs.

## Working with it

```bash
ralph up                         # sync the source, build + install + register agent
t-man status flows               # check the serve agent and its command
t-man restart flows              # after a config change or a manual rebuild
t-man logs flows --stderr
ralph disable thismoon/flows && ralph up --enable-cleanup   # pre_uninstall removes the agent, then binary cleanup
```

Removing the agent leaves `~/.local/state/flows` and `~/.config/flows` in
place.

## See also

- Source + module notes: `services/flows/CLAUDE.md`
- Grant keys and what a load refuses: `services/flows/config.md`
- Runtime behaviour, doctor checks, failure modes: `services/flows/operating.md`
- The sandbox shape across the fleet: `docs/SANDBOXING.md`, "flows: each
  step in its own sandbox"
