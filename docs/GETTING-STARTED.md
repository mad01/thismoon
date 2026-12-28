# Getting started

There are two ways to put thismoon on a Mac:

- **One tool with mise.** A standalone binary with its web UI on
  a localhost port. Right for trying a single tool, for CI, or when you don't
  want a fleet of launchd agents on the machine.
- **The fleet with [ralph](https://github.com/mad01/ralph).** Every component
  built from source, services running as launchd agents, `<name>.this`
  addresses in every browser, and the wiring that lets the tools feed each
  other.

The install commands look similar; what you end up with doesn't. This guide
covers both paths, what each one gives you, and how to verify the result.

## What each path gives you

| | mise | ralph fleet |
|---|---|---|
| What installs | one binary | every component, built from the repo |
| Web UI address | `http://127.0.0.1:<port>` | `http://<name>.this/` |
| Services run as | a t-man agent you add, or a process in your terminal | launchd agents managed by t-man |
| Fleet wiring (status page, shared event log, agent hints) | no | yes |
| Updates | `mise upgrade`, per tool, on releases | `ralph up`, whole fleet, on every merge to main |

A single tool standalone is fully functional. The fleet makes each tool
better. [status](../services/status/README.md) watches every service with a
30-day uptime history, every service reports problems to one audit log at
`events.this`, and [belt](https://github.com/mad01/belt) turns your agent memory
and other sessions' uncommitted edits into hints inside your agent sessions.

## Prerequisites

- **macOS on Apple Silicon.** darwin/arm64 is the only build target
  ([docs/adr/0007](adr/0007-macos-arm64-only-artifacts.md)).
- **Go 1.27.5 or newer**, for the fleet path and `go install`. Everything
  builds from source.
- **Xcode Command Line Tools** (`xcode-select --install`), for the fleet path
  and `go install`. csl, from
  [its own repo](https://github.com/mad01/code-search-local), compiles its
  tree-sitter grammars with cgo, which needs a C toolchain.
- **[mise](https://mise.jdx.dev)**, for the one-tool path and the easiest
  ralph install.

## One tool with mise

[mise](https://mise.jdx.dev) reaches the same release tarballs through its
`github` backend. Every component here releases from this one repository
under its own tag prefix (`deps/v0.22.0`, `present/v1.31.0`). So mise
needs a tool alias per component and a `version_prefix` that picks the
component's tags out of the shared feed. Two commands put present on your PATH:

```sh
mise tool-alias set present github:mad01/thismoon
mise use -g "present[version_prefix=present/]"
```

The first writes a `[tool_alias]` entry to `~/.config/mise/config.toml` and
the second a `[tools]` entry, so the same setup as config is:

```toml
[tool_alias]
present = "github:mad01/thismoon"

[tools]
present = { version = "latest", version_prefix = "present/" }
```

The alias is the binary name and the prefix is the component's directory
name under `services/` or `tools/`. So both commands take the same word for
every component below:

| Component | Alias | `version_prefix` |
|-----------|-------|------------------|
| deps | `deps` | `deps/` |
| events | `events` | `events/` |
| present | `present` | `present/` |
| speak | `speak` | `speak/` |
| status | `status` | `status/` |

That is every proven component from the [README](../README.md) tables. The
other components release the same way, but they are still settling and aren't
worth installing standalone yet.

A tool that moved to its own repo tags its releases plain `vX.Y.Z`, so mise
needs no alias and no `version_prefix` for it. csl, belt, suspenders, worklog,
srtspec, humanizer, t-man, d-man and toss-bin are such tools:

```sh
mise use -g github:mad01/code-search-local   # csl
mise use -g github:mad01/t-man
```

The README's [list of promoted tools](../README.md#tools-promoted-out-of-the-monorepo)
has the command for each.

Each alias installs into its own directory, so any number of components sit
side by side, and `mise upgrade` re-resolves each one within its own
prefix. Don't skip the alias: `mise use` on the bare `github:mad01/thismoon`
backend keys every component to the same tool, so a second component
overwrites the first.

mise installs the binary and nothing else. A working tool takes up to three
steps, and mise is only the first. You run the other two yourself, by hand
or from whatever manages your machine's config.

| Step | What | Who runs it |
|------|------|-------------|
| 1 | Install the binary | mise |
| 2 | Run the service, for a component that has one | you, with t-man or in a terminal |
| 3 | Apply config | you, by hand or from your config repo |

What this path doesn't set up: no `.this` hostname (that comes from d-man),
no status monitoring, no shared event log, and no rebuild-on-merge. Each
tool updates through `mise upgrade` when a release is tagged, independent of
the rest.

### Step 1: install the binary

The two commands above put the binary on your PATH. Everything the tool does
on its own then works: the CLI, the web UI on its localhost port, and the
MCP stdio server once you register it in step 3. Releases are cosign-signed;
[RELEASING.md](RELEASING.md) shows how to verify a download by hand.

### Step 2: run the service

Only a component with a web service needs this step. Each one starts
straight from your shell and serves until you stop it:

| Component | Command | Port |
|-----------|---------|------|
| deps | `deps serve` | 7429 |
| events | `events serve --port 7430` | 7430 |
| present | `present serve` | 7423 |
| speak | `speak serve --port 7425 --tts-url http://127.0.0.1:8765` | 7425 |
| status | `status serve --port 7426` | 7426 |

To keep a service running as a launchd agent, use
[t-man](https://github.com/mad01/t-man), which installs with the
`mise use -g github:mad01/t-man` line above. Give
t-man the shim path (`$HOME/.local/share/mise/shims/<tool>`) and the command
from the table. t-man bakes the resolved command into the launchd plist, and
a versioned install path stays on the old build after `mise upgrade`:

```sh
t-man add --name present -- "$HOME/.local/share/mise/shims/present" serve
```

Two components need more than the command. deps runs its Go scans with
the `go` on the service's PATH. speak needs a text-to-speech engine at the
`--tts-url` address, or a provider key in its environment. Each component's
README has the details. The `.this` names come from d-man, which lives in
its own repo, [mad01/d-man](https://github.com/mad01/d-man). It binds port
80 and writes `/etc/hosts`, so it runs as root; its README covers that.

A service started this way runs without the sandbox that the fleet recipes
put around it. To add the sandbox by hand, see
[A service from a mise install](SANDBOXING.md#a-service-from-a-mise-install).

### Step 3: apply config

No binary ships config, and neither mise nor a service writes any. What a
tool needs is yours to add, by hand or from your own config repo:

- **The tool's config file.** Each component's README says what it reads.
  csl, for one, indexes nothing until a `config.yaml` names the directories
  that hold your checkouts; the walkthrough is in
  [its own guide](https://github.com/mad01/code-search-local/blob/main/docs/getting-started.md).
- **MCP servers, hooks and instruction files.** See
  [Wire up your agent](#wire-up-your-agent).
- **Skills.** Symlink a directory under `skills/` from a clone of this repo,
  or of [mad01/skills](https://github.com/mad01/skills), into
  `~/.claude/skills`.

Without mise, everything also installs from the module path:

```sh
go install github.com/mad01/thismoon/services/present/cmd/present@main
```

`@main` builds the newest commit. `@latest` picks the last
[module tag](RELEASING.md#the-module-tag), which moves only when the
shared packages change, so it can build an older present.

or from a checkout:

```sh
make -C services/present install    # one component
make install-all                    # everything
```

## The fleet with ralph

ralph reconciles a machine against TOML recipes. This repo ships a recipe
per component under `recipes/`, so pointing ralph at the repo installs the
whole platform and keeps it current.

### 1. Install ralph

```sh
mise use -g github:mad01/ralph
# or
go install github.com/mad01/ralph/cmd/ralph@latest
```

### 2. Initialize

```sh
ralph init
```

An interactive setup that creates `~/.config/ralph/config.toml`. ralph is a
dotfiles manager first, and the fleet rides on its package and recipe
machinery, so init also asks where your dotfiles repo lives.

### 3. Point ralph at this repo, t-man, srtspec and d-man

Add to `~/.config/ralph/config.toml` (or to the config in your own dotfiles
repo):

```toml
[[recipe_sources]]
name = "thismoon"
url = "git@github.com:mad01/thismoon.git"
ref = "main"
update = true

[[recipe_sources]]
name = "t-man"
url = "git@github.com:mad01/t-man.git"
ref = "main"
update = true

[[recipe_sources]]
name = "srtspec"
url = "git@github.com:mad01/srtspec.git"
ref = "main"
update = true

[[recipe_sources]]
name = "d-man"
url = "git@github.com:mad01/d-man.git"
ref = "main"
update = true
```

ralph clones the repo into `~/.config/ralph/sources/thismoon` and discovers
every recipe in it, merged under the identity `thismoon/<recipe>`. With
`ref = "main"` and `update = true`, every `ralph up` pulls main before
applying; pin `ref` to a tag or commit to stay put. The clone runs over SSH,
so the machine needs an SSH key registered with GitHub.

t-man ships its recipe from its own repo,
[mad01/t-man](https://github.com/mad01/t-man), and every service recipe here
depends on it (`packages.t_man`). The second stanza adds it, cached under
`~/.config/ralph/sources/t-man` with the identity `t-man/t-man`. Without it,
`ralph up` stops on a validation error that names `packages.t_man`. The
source name must be `t-man`, because the recipe builds from that cache
path.

srtspec, the sandbox launcher behind `~/code/bin/srt-run`, is the same: every
sandboxed service recipe here depends on `packages.srtspec` and
`builds.srtspec_chmod_srt_run`, and the third stanza is what defines them. Its
name must be `srtspec`.

The fourth stanza brings d-man, the `.this` front door, from its own repo.
Keep its name `d-man`: its recipe builds from
`~/.config/ralph/sources/d-man`.

These four run the services. The rest of the fleet is one more stanza each,
in the same form: `belt`, `code-search-local` (csl), `suspenders`, `worklog`,
`skills`, `humanizer` and `toss-bin`. The later steps on this page assume
`belt` and `code-search-local`;
[`examples/dotfiles/config.toml`](../examples/dotfiles/config.toml) has every
stanza but `toss-bin` written out.

### 4. Declare the machine's profiles

```sh
ralph profile set personal    # or: work, or both
```

This writes the git-ignored `~/.config/ralph/config.local.toml` beside your
config, the per-machine answer to "what kind of machine is this". Your own
profile-gated recipes and profile-gated `[[recipe_sources]]` key off it, and
so do the `profiles` gates in agent-sync's mods and servers files. belt never
reads it: a machine class that allows direct pushes to main gets a belt config
with `git-push-main` disabled ([docs/adr/0010](adr/0010-standalone-guard-tool-configs.md)).
thismoon's recipes carry no profile gate of their own: to keep one off a
machine class, override it from your config
(`[recipes_config.overrides."thismoon/<name>"]`) or from a role source's
`overrides.toml`. Do this before the first `ralph up`: a machine with no
profiles silently skips every profile-gated recipe and source, and only
`ralph doctor` will mention it.

### 5. First `ralph up`

```sh
ralph up            # add --dry-run to preview
```

What happens on this run:

1. ralph pulls each source into its cache, `~/.config/ralph/sources/<name>`.
2. Each component builds with its own Makefile out of that cache and
   installs to `~/code/bin` (codesigned with a local identity when one is
   present; the `codesign` recipe creates it first, which prompts once for
   your login password). Add `~/code/bin` to your PATH if it isn't there
   yet; the verify commands below run from it.
3. Each web service registers as a t-man launchd user agent (`present` on
   port 7423, `csl-web` on 7424, and so on) and starts. Service recipes
   depend on t-man, so it's in place before they need it.

Later runs are incremental: a component rebuilds when its source repo has a
new commit, even one outside the component's own directory. A service
restarts only when the installed binary's bytes actually differ.

### 6. Register the d-man daemon (the one sudo)

[d-man](https://github.com/mad01/d-man) is the `.this` front door: it writes a
managed block into `/etc/hosts` and reverse-proxies `127.0.0.1:80` by `Host`
header. Both need root, so it runs as a root launchd daemon, and registering
it is a deliberate manual step: `ralph up` keeps printing the
`t-man --daemon add` command below until the daemon exists.

First write a routes file at `~/.config/d-man/routes.toml`. Which `.this`
names exist is a per-machine choice, so no public recipe writes this file
for you:

```toml
suffix = "this"

[[route]]
name = "csl"
port = 7424

[[route]]
name = "present"
port = 7423

[[route]]
name = "status"
port = 7426
```

Add a `[[route]]` per service you want a name for (ports in the table
below; full format in
[d-man's README](https://github.com/mad01/d-man/blob/main/README.md)).
Then register the daemon:

```sh
sudo t-man --daemon add --name d-man -- \
  $HOME/code/bin/d-man serve --config $HOME/.config/d-man/routes.toml
```

That's the only sudo the platform needs. Afterwards the daemon watches its
routes file, so edits apply on save. It also watches its own binary, so a
rebuild by `ralph up` makes it exit and launchd relaunch the new build. The
full walkthrough, including the optional block-page CA, is in
[recipes/d-man/SETUP.md](https://github.com/mad01/d-man/blob/main/recipes/d-man/SETUP.md)
in the d-man repo.

### 7. Verify

```sh
ralph doctor       # config, symlinks, missing tools
t-man list         # every registered agent and its running state
csl doctor         # the search daemon and its index
open http://status.this/
```

`status.this` shows a card per t-man-managed service with a 30-day uptime
strip. Green across the board means the fleet is up.

Green from `csl doctor` does not mean csl is indexing anything. An
unconfigured csl is a valid starting state and passes every check as long as
the `csl-web` agent ralph registered is up (the two web probes fail without
it). Which
directories a machine indexes is yours to declare in
`~/.config/csl/config.yaml` (a `dirs` list; the worked overlay recipe is
[`examples/dotfiles/recipes/csl-config/`](../examples/dotfiles/recipes/csl-config/)).
Then `csl repo --list` should show your checkouts, and the first `csl search`
builds the index. The recipe's `repo` and `repo-sync` shell functions land in
`~/.config/ralph/generated/generated_functions.sh`, which ralph's rc snippet
sources.

### What done looks like

These addresses answer in any browser and in `curl`, one per declared route
(the example `routes.toml` above declares three of them; add the rest as
you want them):

| Address | Service | Port |
|---|---|---|
| `csl.this` | csl | 7424 |
| `deps.this` | deps | 7429 |
| `events.this` | events | 7430 |
| `flows.this` | flows | 7434 |
| `moondb.this` | moondb | 7433 |
| `present.this` | present | 7423 |
| `speak.this` | speak | 7425 |
| `status.this` | status | 7426 |

The names are whatever your `routes.toml` says; each recipe fixes its
service's port. The `csl.this` row needs the
`code-search-local` source. The CLI tools (agent-sync, t-man, and the ones you
added a source for) sit in `~/code/bin`.

A `<name>.this` address needs d-man running; every service in the table
above also answers on plain `http://localhost:<port>` with no d-man setup
at all. Beyond ports, each component resolves its own flags, env vars, and
config file the same way: flag > env > config file > compiled default, with
config files under `~/.config/<tool>/`. See
[Configuration](../README.md#configuration) in the README, and the
component's own `config.md` for its specific keys.

## What the fleet adds

```
             you  +  your agent
                     |
            http://<name>.this/
                     |
        d-man: /etc/hosts + proxy on :80
                     |
    csl   present   events   deps   status   ...
        launchd agents, managed by t-man
```

- **t-man runs everything.** Every service is a launchd agent with
  `t-man logs <name>` for output and `t-man restart <name>` for a bounce.
- **d-man names everything.** One routes file maps names to ports, and every
  client on the machine resolves them, Safari and `curl` included. The
  shared web UI's command palette lists whichever services are up right now,
  fed by d-man's live site list.
- **status watches everything.** It probes each t-man service once a minute,
  keeps 30 days of uptime, and flags a service whose running binary is older
  than the one installed on disk.
- **events collects from everything.** Services report warnings and errors
  to `events.this`, one audit log instead of a folder of log files.
- **belt and moondb close the loop for agents.** moondb records every edit
  an agent session makes; belt's hints surface your agent memory and the
  files other sessions edited but never committed, in Claude Code sessions.

[HOW-IT-FITS-TOGETHER.md](HOW-IT-FITS-TOGETHER.md) is the longer version of
this argument: what the connections between the tools add up to, the ralph
vocabulary, and the full rollout order including the private overlay layer.

## Wire up your agent

The MCP column in the [README](../README.md) component tables marks which
components ship an MCP server; csl, worklog and humanizer ship one from their
own repos. Each of those serves MCP over stdio through a subcommand
(`csl mcp`, for example). Register that command as a stdio server
in your agent's MCP configuration and the agent reads the same local data
you do. For Claude Code that's one command per tool:

```sh
claude mcp add --scope user csl -- csl mcp
```

`--scope user` registers the server for every project; without it Claude
Code registers the tool for the current directory only. Registration alone
does not change what the agent reaches for: each MCP-bearing component's
README carries a CLAUDE.md section that tells the agent when to use its
tools. The csl one also says when to use the CLI instead of the tools, and
keeps the agent on lexical search until the semantic index exists. The csl
recipe links it to `~/.claude/CLAUDE.csl.md` for an
`@~/.claude/CLAUDE.csl.md` import line, and
`csl docs --claude-md >> ~/.claude/CLAUDE.md` appends it instead.

Registration is deliberately not part of the public recipes. Which agents
run on a machine, with which servers and which config, is machine-private
wiring. It lives in your own config repo as small companion recipes
layered over these ([docs/adr/0006](adr/0006-recipe-layering-and-platform-deps.md)).
The same split covers belt's Claude Code hooks and per-machine config files
like csl's index list: the public recipe installs the binary, your private
overlay wires it up.

Every piece of that wiring has a worked example in
[`examples/dotfiles/`](../examples/dotfiles/).
[`recipes/agent-config/`](../examples/dotfiles/recipes/agent-config/)
is for the MCP server set and for the settings block that turns belt's
guards and hints on (explained hook by hook in
[belt's docs/hooks.md](https://github.com/mad01/belt/blob/main/docs/hooks.md)). agent-sync
([tools/agent-sync/README.md](../tools/agent-sync/README.md)) applies both
on every `ralph up`.
[`recipes/claude-hooks/`](../examples/dotfiles/recipes/claude-hooks/) is for
belt's own config file. The
`prefer-csl` hint is the one that matters for csl, handing a multi-file
`grep` in an indexed repo back as the equivalent `csl search` command, with
the `csl_search` call after it.
[`CLAUDE.md.example`](../examples/dotfiles/CLAUDE.md.example) is for the
instruction file that teaches the agent when to reach for which tool. The
skills load without registration of their own: their recipes symlink them into
`~/.claude/skills`, and they load when invoked by name or when a task matches.
`/present` and `/upgrade-note` come from this repo, `/decision-records`,
`/golang-pro`, `/golang-style`, `/handoff` and `/loom` from
[mad01/skills](https://github.com/mad01/skills), and `/worklog` and
`/humanizer` from their tools' repos. The MCP-backed ones assume their server
from this section is registered.

### Claude Code mods

Mods are optional Claude Code plugins that run inside the session: status
lines under the prompt, bands above it, and observers on tool calls. They live
in two repos, and each repo is its own plugin marketplace:

| Marketplace | Repo | Mods |
|---|---|---|
| `skills` | [mad01/skills](https://github.com/mad01/skills) | ask-box, loom-pane, panel-policy, session-band, status-table |
| `humanizer` | [mad01/humanizer](https://github.com/mad01/humanizer) | humanizer-gate |

They only add to what you see. No skill, hook, or service needs a mod.
belt stays the guard: a mod hook that throws or times out is skipped, so no
rule may rely on one
([docs/adr/0021](adr/0021-mods-additive-claude-ui-layer.md)). Codex never
loads a mod.

Register a marketplace from its checkout, then install the mods you want:

```sh
claude plugin marketplace add ~/.config/ralph/sources/skills
claude plugin install session-band@skills --scope user
```

On a fleet machine the checkout is ralph's sources cache, as above;
elsewhere any clone works, and `claude plugin marketplace add mad01/skills`
needs none. When the marketplace is a local directory, Claude Code runs each
installed mod from its folder in that checkout; `claude plugin list --json`
names the folder as `readFromFolder`. A new session loads the folder as it
stands, and `/reload-plugins` loads it into one that's already open. Each
mod's README says what it shows and where its signals come from.

Like the MCP set, which mods a machine runs is machine-private.
[`recipes/agent-config/`](../examples/dotfiles/recipes/agent-config/) keeps
the list in your config repo (one file per marketplace, each mod marked on,
off or retired), and agent-sync reconciles it on every `ralph up`. To work on
a mod, see the
[dev loop](https://github.com/mad01/skills/blob/main/mods/CLAUDE.md) in its
repo.

## Updating

**Fleet:** merging to main is the deploy. The next `ralph up` on each
machine pulls the source cache, rebuilds the components of each source repo
that has a new commit, and restarts their services when the installed
binary changed. d-man restarts itself when its binary changes, so updates stay sudo-free. If an
install ever lands without a restart, `status.this` shows the service as
"Stale binary" and fires a notification; `t-man restart <name>` clears it.

**mise:** `mise upgrade <alias>` re-resolves the newest tag under the
component's prefix. Tools track tagged releases, so you update when a
release is cut rather than on every merge. Restart the t-man agent yourself
if the tool runs as a service. The restart only helps when the agent was
registered with the mise
shim path (`$HOME/.local/share/mise/shims/<tool>`). A plist that names a
versioned install directory keeps running the old build, and re-adding the
agent with the shim path is the fix.

**Mods:** a merged mod change reaches a machine when the marketplace
checkout updates. On a fleet machine the next `ralph up` pulls the sources
cache; elsewhere, pull the clone. A new session loads the change, and
`/reload-plugins` loads it into an open one. A mod change also bumps the
version in the mod's `.claude-plugin/plugin.json` to mark the change, but
the bump isn't what ships it. `claude plugin list --json` shows the install
record's `version` beside `folderVersion`, the version in the folder, and
`claude plugin update <mod>@skills --scope user` brings the record in
step.

To retire a mod, run `claude plugin uninstall <mod>@skills --scope user`.
It removes the install record, the `enabledPlugins` entry, and the mod's
data folder (`--keep-data` keeps the folder). The cached copy stays on
disk, marked as orphaned.

Under managed settings or a Team or Enterprise login, Claude Code's
built-in plugin guard skips the hooks user-installed mods register on some
events. Version 0.2.1 of session-band and 0.1.1 of panel-policy stop
hooking those events; on older versions, session-band's deny count never
moves. If `claude --debug` reports a mod's hook as skipped, bring the
checkout up to date and start a new session. belt's settings hooks aren't
affected.
