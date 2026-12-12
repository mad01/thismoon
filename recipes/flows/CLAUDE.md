# `flows` recipe

Builds and installs the `flows` CLI and web service and registers
`flows serve` as a launchd user agent via t-man, under the srt sandbox.
Source lives in this repo: `services/flows/` (see `services/flows/CLAUDE.md`).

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
  --extra-log sandbox=… -- srt-run ~/.config/srt/flows.json /usr/bin/env
  PATH=<PATH> flows serve --port 7434 --state-dir ~/.local/state/flows
  --config ~/.config/flows`.
  Idempotent; `run = "always"` self-heals if the agent was removed. Guarded
  on t-man being on PATH. With `~/.config/flows/unsandboxed` present it
  registers `flows serve` without srt-run (see below).
- **`dotfiles.flows_srt_settings`**: links `flows.srt.json` to
  `~/.config/srt/flows.json`. The file is rendered from `spec.access` in
  `services/flows/service-info.yaml` by `make sandbox-settings`; edit the
  manifest, not the JSON.
- **`pre_uninstall`**: removes the t-man agent before cleanup deletes the binary.
- **`flows-service-test.sh`** (`make test-recipes`): runs the registration
  hook against a scratch HOME and a stand-in t-man, with and without the
  marker file.

serve starts with no config at all: a missing `~/.config/flows` means no
workflows, and serve then only follows the events feed.

## What a step can do inside the sandbox

A run step is a child process of serve, so it inherits serve's sandbox. Each
fact below follows from `flows.srt.json` and was seen in a probe of serve
under `srt-run` with these settings.

A step can:

- run tools from `~/code/bin` and from any directory outside the home
  directory: `/opt/homebrew/bin`, `/usr/local/bin`, `/usr/bin`, `/bin`.
- run a script kept under `~/.config/flows/`, such as
  `~/.config/flows/bin/check`. The sandbox reads that directory and never
  writes it, so no step can change a script or a workflow.
- read `~/code/bin`, `~/.config/flows`, `~/.local/state/flows` and files
  outside the home directory.
- write `~/.local/state/flows` and the temp dirs (`/private/tmp`,
  `/private/var/folders`, where `$TMPDIR` points).
- connect to loopback: events on 7430, flows itself on 7434, any other local
  port.

A step cannot:

- read anything else under `~`: `~/.ssh`, `~/.gitconfig`, `~/bin`, code
  checkouts. It fails with "Operation not permitted", also when it tries
  to run a script from there.
- write anywhere else, `~/.config/flows` included.
- reach a host off the machine. The settings allow no host, so srt's proxy
  refuses every one (curl reports a 403).
- run a tool that only mise provides. The mise shims and installs sit
  under `~`, which the sandbox does not read, and serve's PATH leaves them
  out, so serve stops at load on such a name.

A step can write the state directory, so it could change flows' own run
files and feed cursor. Treat every workflow as code that runs with serve's
grants.

Some tools read a file under `~` when they start and carry on when they
cannot: `jq` looks for `~/.jq`, `curl` reads `~/Library/Preferences`. The
step works, but each such read is a denial, and sandbox-watch raises a
banner for it. To silence one on a machine, add a line such as
`^flows · jq\([0-9]+\) · file-read-data · /Users/[^/]+$` to
`~/.config/sandbox-watch/ignore.conf` (`recipes/speak/CLAUDE.md`).

To give one machine more, use the expansion layer
`~/.config/srt/flows.local.json` (`docs/SANDBOXING.md`, "The machine-local
expansion layer"): another read or write root, or a host. A workflow file
linked from a repo checkout reads only when the link's target is allowed
too, since seatbelt checks the resolved path. `srtspec explain flows`
prints the merged policy; `t-man restart flows` applies it.
`t-man logs flows --source sandbox` shows the denial ledger.

## Running outside the sandbox

Off by default. The owner of a machine turns it on for that machine:

```sh
mkdir -p ~/.config/flows && touch ~/.config/flows/unsandboxed
ralph up      # the hook registers flows serve without srt-run; t-man restarts it
t-man status flows | grep Command     # Command: ~/code/bin/flows [serve ...]
```

To turn it off again:

```sh
rm ~/.config/flows/unsandboxed
ralph up
t-man status flows | grep Command     # Command: ~/code/bin/srt-run [~/.config/srt/flows.json ...]
```

Outside the sandbox every step runs with the user's full access: it reads
every file the user can (keys and tokens included), writes anywhere and
reaches any host. Only the registration hook reads the marker, at
`ralph up`; flows never does. The marker lives in the config directory
because no sandboxed step can write there, so no step can turn its own
sandbox off. A consuming repo may also ship the marker from a companion
recipe, as a file or a link.

## The PATH serve gets

serve runs with the PATH
`~/code/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin`,
inside the sandbox and outside it: the directories the sandbox lets a step
run tools from. serve resolves a bare command name in a step once, when it
starts, on that PATH, and every step gets the same PATH. srt-run would put
`~/.local/share/mise/shims` in front of it, a directory the sandbox cannot
read, so every lookup through it would raise a sandbox-watch banner. The
hook therefore starts serve through `/usr/bin/env PATH=...` inside srt;
outside it, t-man's `--path` sets the same value.

`flows doctor` run from a shell checks the config with the shell's PATH, so
its `config-loads` check can pass for a tool that serve does not find. To
check with serve's PATH:

```sh
env PATH="$HOME/code/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin" flows doctor
```

When serve stops on a name it did not find, `t-man logs flows --stderr`
shows the load error with the PATH it searched. Give such a step an
absolute path in a directory the sandbox reads.

## A first workflow

One step that prints the run's state document. `cat` is in `/bin`, so it
runs inside the sandbox.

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
"Operation not permitted" hit the sandbox: see above.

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

- the workflows under `~/.config/flows/`, and the `unsandboxed` marker on a
  machine that opts out.
- `depends_on = ["packages.t_man"]` references the dotfiles t-man recipe's
  package key: the merged config must include the dotfiles recipes for
  validation to pass.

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
- Runtime behaviour, doctor checks, failure modes: `services/flows/operating.md`
