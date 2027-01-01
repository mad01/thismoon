# thismoon

![thismoon: local-first developer tools for macOS, shared with your coding agent. A hand-drawn style sardine tin stands open under the moon, and one of its three sardines hands another a wrench.](docs/assets/banner.png)

Give your coding agent the same tools you use, on your own disk.

thismoon is a fleet of local-first developer tools for macOS on Apple
Silicon, built to share with coding agents such as Claude Code and Codex.
It covers dependency scanning, briefing pages and slide decks, text to
speech, an event log, the edit history of agent sessions, workflows, and
uptime monitoring.
Each one is a small web service on its own `http://<name>.this/` address and
a CLI; most are also [MCP](https://modelcontextprotocol.io) servers, so you
and your agent work against the same local data. The event log you browse
is the one Claude queries; the briefing an agent writes is the page you read
at `present.this`. Services are sandboxed launchd agents, the
MCP servers run sandboxed too, notifications are native, binaries are
codesigned. No cloud, no accounts: your code, notes, and dashboards stay
on your disk.

This monorepo is the starting point for a project. A tool starts here, and
when it is mature, or relevant on its own, it is
[promoted to a stand-alone repo](#tools-promoted-out-of-the-monorepo). Promoted so far:

- [t-man](https://github.com/mad01/t-man): launchd agent and daemon manager
- [d-man](https://github.com/mad01/d-man): front door for the `.this` names
- [toss-bin](https://github.com/mad01/toss-bin): moves files to a dated trash
- [humanizer](https://github.com/mad01/humanizer): finds AI-writing patterns in prose
- [belt](https://github.com/mad01/belt): guard and hint hooks for agents
- [code-search-local (csl)](https://github.com/mad01/code-search-local): code search over local checkouts
- [suspenders](https://github.com/mad01/suspenders): git secret scanner and hook runner
- [worklog](https://github.com/mad01/worklog): task state that survives a session
- [srtspec](https://github.com/mad01/srtspec): sandbox settings renderer and launcher
- [skills](https://github.com/mad01/skills): agent skills and Claude Code mods
- [moon-kit](https://github.com/mad01/moon-kit): the Go packages these tools share
- [moon-webkit](https://github.com/mad01/moon-webkit): the web UI kit behind every service page

What each one is and how to install it is in
[Tools promoted out of the monorepo](#tools-promoted-out-of-the-monorepo), at the end of this page.

One of the things I use daily is the reading support. The shared web chrome
has a fixation toggle that bolds the first half of every word to pull your
eye along the line. present can read a page aloud section by section at
a speed you pick, with speak preparing the audio ahead of you. For a long
briefing that combination is easier on the eyes and the attention, and it
genuinely helps if you read with dyslexia. speak's MCP tools extend it to
agents. An agent can hand it a markdown file and it reads the whole thing
aloud on the speakers, so you can take in a long doc by ear.

This is a personal project in the plainest sense: each tool grew out of a
problem I hit building my own things. An agent that pushed straight to
master, internal names that nearly reached a public commit, sessions
re-deriving what a previous session had already worked out. I experiment
here first, run everything daily on my own machines, and plan to keep
building and sharing in the open. The hope is that some of these tools earn
a place in someone else's setup too; the State column below is the honest
record of what has stuck on mine.

> [!NOTE]
> I run this as one system: [ralph](https://github.com/mad01/ralph) installs
> and updates everything. The core set (ralph,
> [t-man](https://github.com/mad01/t-man),
> [d-man](https://github.com/mad01/d-man),
> [csl](https://github.com/mad01/code-search-local),
> [belt](https://github.com/mad01/belt),
> [suspenders](https://github.com/mad01/suspenders),
> [humanizer](https://github.com/mad01/humanizer),
> [worklog](https://github.com/mad01/worklog), events, present,
> [toss-bin](https://github.com/mad01/toss-bin)) is what I use
> daily, wired together. Every tool works standalone, but some run degraded
> that way: belt does nothing until its hooks are wired, and events is only
> as useful as what reports into it. The cross-tool loops (search hints,
> guard audit trails, memory injection) exist only in the full setup. The
> remaining services are easier to leave out. If you take just one thing,
> csl is the best standalone pick.

From this repo, start with one tool: present, for the briefing pages your
agent writes, through [mise](https://mise.jdx.dev):

```sh
mise tool-alias set present github:mad01/thismoon
mise use -g "present[version_prefix=present/]"
```

or install the whole fleet with [ralph](https://github.com/mad01/ralph)
(see [Install](#install)).

## Component states

The **State** column in the tables below says how settled a component is, not
how well it works — everything listed is running on real machines.

- **proven** — earns its keep, used often enough that it is likely to stick.
  Treat its shape and interfaces as stable.
- **evaluating** — works, but still on trial. It might graduate to proven, or
  it might be reworked or dropped once it's had a fair run.
- **experimental** — early and unsettled. Expect it to change or disappear;
  don't build anything load-bearing on top of it yet.

A component only moves up once it's been used enough to trust. The lower two
levels are honest labels: some of them won't stay. The tables are sorted by
state, proven first, then by name.

## Services

Long-running local web services under `services/`, each on its own `*.this`
address, managed as launchd agents by
[t-man](https://github.com/mad01/t-man).

| Service | What it does | Interfaces | State |
|---------|--------------|------------|-------|
| [deps](services/deps/README.md) | Supply-chain scanner: checks dependencies against OSV.dev, flags advisories | web · CLI · MCP | proven |
| [events](services/events/README.md) | Local event and audit log in a JSONL store that readers follow with their own cursor | web · CLI · MCP | proven |
| [present](services/present/README.md) | Single-page HTML briefings and slide decks, authored as structured JSON | web · CLI · MCP | proven |
| [speak](services/speak/README.md) | Reads markdown aloud through a local TTS model | web · CLI · MCP | proven |
| [status](services/status/README.md) | Status page with 30-day uptime history for the fleet | web · CLI | proven |
| [flows](services/flows/README.md) | Runs declared workflows that events start: durable runs of commands and named waits | web · CLI | experimental |
| [moondb](services/moondb/README.md) | Edit history between commits: every file edit an agent session makes, linked to the turn and prompt behind it | web · CLI · MCP | experimental |

The `.this` names come from d-man, which has [its own repo](#tools-promoted-out-of-the-monorepo).

## Tools

CLI tools under `tools/`, installed to your local bin.

| Tool | What it does | Interfaces | State |
|------|--------------|------------|-------|
| [agent-sync](tools/agent-sync/README.md) | Syncs Claude Code settings, mods and MCP servers from a data repo onto the machine | CLI | experimental |

The other CLI tools that started here have [their own repos](#tools-promoted-out-of-the-monorepo),
listed at the end of this page.

The MCP column is the AI half of the toolbox. Register those components as
stdio MCP servers. Then your agent gets the audit log, the briefing pages,
and the edit history you already use, reading the same files you do rather
than a copy of them.

## Skills

Alongside the binaries, `skills/` ships two agent skills: instructions
Claude Code and Codex load on demand. Invoke one by name (`/present`)
or let the agent pick it up when a task matches its description. Each
skill's ralph recipe symlinks it into `~/.claude/skills` and
`~/.agents/skills`, so a fleet machine has them in every session; without
ralph, symlink the skill directory there yourself.

| Skill | Use it when | Backed by |
|-------|-------------|-----------|
| [present](skills/present/SKILL.md) | a work summary or research result deserves a scrollable briefing page with graphs and charts | the present service |
| [upgrade-note](skills/upgrade-note/SKILL.md) | a change to this repo needs an action on machines that already run the tools, and its note file in `docs/upgrade-notes/` has to be written or reviewed | nothing (guidance only) |

The skills that work in any repo (`decision-records`, `golang-pro`,
`golang-style`, `handoff`, `loom`) are in
[mad01/skills](https://github.com/mad01/skills), and `worklog` and
`humanizer` ship beside their tools.

The skill is the workflow; the MCP server or service behind it is its hands.
A skill loads fine without its backing component, but its tool-backed steps
have nothing to call — registration is machine-private wiring (see
[docs/HOW-IT-FITS-TOGETHER.md](docs/HOW-IT-FITS-TOGETHER.md)).

## Memory and hooks

Every agent session starts with an empty context window. On a fleet machine
the stores below carry context from one session to the next, and belt's hooks
inject the memory store without the agent having to ask:

| Store | Holds | Reaches the session through |
|-------|-------|-----------------------------|
| agent-memory | facts about you, for every agent on every machine (a directory of one-fact files, usually a private git clone, set up from [`examples/dotfiles/recipes/agent-memory/`](examples/dotfiles/recipes/agent-memory/)) | belt's `agent-memory` hint at session start |
| [worklog](https://github.com/mad01/worklog) | where a task stands, keyed by ticket or topic | the `/worklog` skill |
| [handoff](https://github.com/mad01/skills/blob/main/skills/handoff/SKILL.md) | a bridge document for the next session | the `/handoff` skill |
| [events](services/events/README.md) | what the guards, hints and services did | belt's ledger writes it; you query it |

Claude Code's built-in auto memory sits beside these: per repo, per machine,
Claude-only, and managed with `/memory` rather than a CLI. None of the stores
needs a git host: each can stay on the machine or sync through a private
Google Drive folder.
[docs/MEMORY-STACK.md](docs/MEMORY-STACK.md) covers which store gets which
fact, how each one is read and written, how to keep each one private, and
the hook behind each.

The memory hints are one part of belt. Its guards deny risky tool calls
before they run: a push to main, a command that discards uncommitted work,
internal names headed for a public repo. Its other hints advise afterwards,
such as handing back a `csl_search` in place of a recursive grep, or asking
for a humanizer pass before text leaves the machine. Its ledger records
session lifecycle to events. [belt's README](https://github.com/mad01/belt#readme)
lists every guard and hint, and its
[docs/hooks.md](https://github.com/mad01/belt/blob/main/docs/hooks.md) has
the wiring.

## Sandboxed by default

Every service and MCP server in the fleet runs under
[anthropics/sandbox-runtime](https://github.com/anthropics/sandbox-runtime)
(srt). Each gets no network except the hosts its policy names, no reads
under your home directory except what it declares, and writes only to its
own state directory and temp. The policy is a few lines of YAML beside the
code, in the component's `service-info.yaml`:

```yaml
spec:
  access:
    sandbox: srt
    workdir: ~/.local/share/events
    listen: 7430
    reads: [~/code/bin, workdir]
    writes: [workdir, temp]
```

[`srtspec`](https://github.com/mad01/srtspec) renders that to the settings
file srt enforces, and CI fails when the two drift. `srt-run`, the one
launcher every sandboxed process goes through, merges the hosts a machine adds at launch and tags each process.
So when the kernel denies something, `sandbox-watch` can name the process:
a banner, a line in the denial ledger, an event. A third-party binary you
install (an MCP server, a theme watcher) gets the same treatment from a
short manifest in your config repo. The one process srt can't confine, the
text-to-speech engine that needs Metal, keeps a hand-written seatbelt
profile and says so in its manifest.
[docs/SANDBOXING.md](docs/SANDBOXING.md) walks through sandboxing a new
process and explains each piece; the decision is
[docs/adr/0028](docs/adr/0028-sandbox-runtime-replaces-seatbelt.md).

## How it fits together

Three layers, two of them public:

```
thismoon (public)      components + recipes/: the code and how to install it
   ↑ consumed by
ralph (public)         the installer: reconciles machines against TOML recipes
   ↑ configured by
your config repo       machine-private wiring: secrets, host config, overlays
(private)
```

Each component ships with a recipe under `recipes/` that builds it, installs
it, and (for services) registers it as a launchd agent with t-man. t-man and
srtspec ship their recipes from their own repos. Every service recipe here
depends on t-man (`packages.t_man`), and every sandboxed one on srtspec
(`packages.srtspec` and `builds.srtspec_chmod_srt_run`). ralph consumes all
three repos remotely through `[[recipe_sources]]` stanzas in its config:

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
```

Recipes merge under the identity `thismoon/<recipe>`, and the other two as
`t-man/t-man` and `srtspec/srtspec`. Without the `t-man` and `srtspec`
sources, `ralph up` fails validation on the service recipes, because they name
items those two define. With `ref = "main"` and
`update = true`, every `ralph up` pulls main and converges the machine on the
latest recipes; pin `ref` to a tag or commit to stay put. d-man, which gives
the `.this` names, is one more stanza, with `name = "d-man"` and
`url = "git@github.com:mad01/d-man.git"`. So is each of the
[other repos](#tools-promoted-out-of-the-monorepo) you want.

The recipes here are deliberately the public layer only: portable build and
install steps. Anything machine-private lives in your own config repo as small
companion recipes that layer on top: which `.this` names exist, MCP
registration, secrets, config overlays (see `docs/adr/0006`). A change to a service ships by merging to main; the next
`ralph up` on each machine rebuilds and restarts it.

The longer version of this story, what the fleet adds over standalone
tools, the ralph vocabulary, and the rollout order, is
[docs/HOW-IT-FITS-TOGETHER.md](docs/HOW-IT-FITS-TOGETHER.md).
[`examples/dotfiles/`](examples/dotfiles/) is a working private config repo
to start from, including an example global `CLAUDE.md`.

## Install

The short version of both paths is below;
[docs/GETTING-STARTED.md](docs/GETTING-STARTED.md) covers them in depth:
prerequisites, what each path gives you, the step-by-step fleet bootstrap,
and how to verify the result.

### One tool

The fastest path is [mise](https://mise.jdx.dev). It installs the release
tarballs through its `github` backend, one tool alias per component:

```sh
mise tool-alias set present github:mad01/thismoon
mise use -g "present[version_prefix=present/]"
present serve   # web UI on http://127.0.0.1:7423
```

The same two commands with another component's name install it;
[the getting-started guide](docs/GETTING-STARTED.md#one-tool-with-mise)
lists every component worth installing on its own. To keep a service
running, register it as a [t-man](https://github.com/mad01/t-man) agent instead of
running it in a terminal. A tool with its own repo needs no alias; its
command is in the [table below](#tools-promoted-out-of-the-monorepo).

Everything here installs from the module path too:

```sh
go install github.com/mad01/thismoon/services/present/cmd/present@main
```

`@main` builds the newest commit. `@latest` picks an
[old module tag](docs/RELEASING.md#the-old-module-tags) that no longer moves,
so it builds an older present.

or from a checkout:

```sh
make -C services/present install    # one component
make install-all                    # everything
```

Prebuilt darwin/arm64 tarballs hang off each component's GitHub Release,
with `checksums.txt` and a cosign keyless signature.

### The fleet

For the full setup (services as launchd agents, `.this` routing, config
symlinks) on a fresh machine:

1. Install ralph: `mise use -g github:mad01/ralph`
   (or `go install github.com/mad01/ralph/cmd/ralph@latest`)
2. Run `ralph init`, then add the `[[recipe_sources]]` stanzas for thismoon,
   t-man, srtspec and d-man shown above to `~/.config/ralph/config.toml` (or to your
   private config repo)
3. Run `ralph up`
4. Register the d-man daemon (the one sudo step) and verify — walkthrough in
   [the getting-started guide](docs/GETTING-STARTED.md)

See `recipes/` and
[ralph's configuration reference](https://github.com/mad01/ralph/blob/main/docs/configuration.md)
for profiles, host pinning, and overlays.

## Configuration

Precedence is the same across every component: flag > env > config file >
compiled default. Each component documents its own flags, env vars, and
defaults in a `config.md` linked from its README — there's no single
combined reference. Config files live under `~/.config/<tool>/`
(`XDG_CONFIG_HOME` is honored). Services bind
`127.0.0.1` only; see [docs/GETTING-STARTED.md](docs/GETTING-STARTED.md) for
the port table. `<name>.this` addresses need d-man running; every service
also answers on `http://localhost:<port>` with no `.this` setup at all.

## Upgrading

After you update, read [docs/UPGRADING.md](docs/UPGRADING.md). It lists the
actions a change needs on a machine that already runs the tools: an import to
run once, a hook to move, a leftover to delete. If you follow main, read every
entry dated after your last update. With ralph 0.5.0 or later, `ralph up`
prints the new notes for you, and `ralph notes show` lists them again. If you
install releases, read the entries
for your component whose `Since:` version is newer than the one you had.
`<name> version -o json` prints the tag and build time of the build you run.
The page is rebuilt at each release from the note files in
[docs/upgrade-notes/](docs/upgrade-notes/), so notes merged since the last
release are only there.

## Releases

Components release independently: per-component semver tags in the form
`present/v1.2.3`, cut by release-please from conventional commits on merge to
main. Artifacts ship with a `checksums.txt` and a cosign keyless signature.
The full flow, including how to verify a download and how to register a new
component, is in [docs/RELEASING.md](docs/RELEASING.md).

## Layout

| Path | Contents |
|------|----------|
| `services/` | Local web services, one directory per service |
| `tools/` | CLI tools |
| `internal/repocheck/` | Tests that gate the repo as a whole: decision record pointers and tracker IDs |
| `buildinfo.mk` | Makefile fragment that links in the build metadata behind every `/version` |
| `recipes/` | ralph recipes, consumed remotely via `[[recipe_sources]]` |
| `skills/` | Agent skills (Claude Code + Codex), symlinked in by their recipes |
| `examples/dotfiles/` | Worked private config repo: overlays + example CLAUDE.md |
| `llms.txt` | Index of the docs for agents and LLM crawlers, one line per component and guide |
| `llms-full.txt` | The docs `llms.txt` links, whole and in one file, written by `make llms-full` |
| `docs/adr/` | Architecture decision records, pointed at from code and docs as `docs/adr/NNNN` and checked by `go test ./internal/repocheck/` |
| `docs/GETTING-STARTED.md` | Install guide: one tool vs the fleet |
| `docs/HOW-IT-FITS-TOGETHER.md` | The fleet pitch, ralph vocabulary, rollout order |
| `docs/MEMORY-STACK.md` | Which store holds what an agent should remember, and the hooks behind them |
| `docs/RELEASING.md` | Release process |
| `docs/SANDBOXING.md` | Sandboxing with srt: how to sandbox a new process, then the launcher, access manifests, machine layers and denial triage |
| `docs/CONTAINER-BUILDS.md` | Package-manager build steps in a throwaway Apple container VM: when it is the right tool, the export-only pattern, the runtime setup |

Everything here is one Go module: `github.com/mad01/thismoon`. The packages the
components share come from two others, moon-kit and moon-webkit. Each component
under `services/` or `tools/` has its own Makefile with `build`, `test`, and
`install` targets; the root Makefile discovers and delegates to them
(`make components` lists them).

## Tools promoted out of the monorepo

These started here and grew into repos of their own. Each one releases there
as plain `vX.Y.Z`, except the skills repo, which has no releases. The ralph
column is the `name` of its `[[recipe_sources]]` stanza, with
`url = "git@github.com:mad01/<repo>.git"`. The name has to match, because the
recipes build from `~/.config/ralph/sources/<name>`. The last two rows are Go
libraries: a machine installs nothing for them.

| What it is | Repo | ralph source | Without ralph |
|---|---|---|---|
| **t-man**: declarative launchd agent and daemon manager; every service recipe here needs it | [mad01/t-man](https://github.com/mad01/t-man) | `t-man` | `mise use -g github:mad01/t-man` |
| **d-man**: the `.this` front door, managed `/etc/hosts` entries and a reverse proxy | [mad01/d-man](https://github.com/mad01/d-man) | `d-man` | `mise use -g github:mad01/d-man` |
| **toss-bin**: moves files to a dated trash folder instead of deleting them | [mad01/toss-bin](https://github.com/mad01/toss-bin) | `toss-bin` | `mise use -g github:mad01/toss-bin` |
| **humanizer**: AI-writing detection and voice profiling (CLI and MCP), with its skill and the humanizer-gate mod | [mad01/humanizer](https://github.com/mad01/humanizer) | `humanizer` | `mise use -g github:mad01/humanizer`; the mod is `/plugin marketplace add mad01/humanizer`, then `/plugin install humanizer-gate@humanizer` |
| **belt**: guard, hint and ledger hooks for agent sessions, with a package for the pi agent | [mad01/belt](https://github.com/mad01/belt) | `belt` | `mise use -g github:mad01/belt` |
| **code-search-local (csl)**: code search over local checkouts (web, CLI and MCP) | [mad01/code-search-local](https://github.com/mad01/code-search-local) | `code-search-local` | `mise use -g github:mad01/code-search-local` |
| **suspenders**: git secret scanner and hook runner | [mad01/suspenders](https://github.com/mad01/suspenders) | `suspenders` | `mise use -g github:mad01/suspenders` |
| **worklog**: work state that survives a session, keyed by ticket or topic (CLI and MCP), with its skill | [mad01/worklog](https://github.com/mad01/worklog) | `worklog` | `mise use -g github:mad01/worklog` |
| **srtspec**: renders the sandbox settings and ships `srt-run`; every sandboxed service recipe here needs it | [mad01/srtspec](https://github.com/mad01/srtspec) | `srtspec` | `mise use -g github:mad01/srtspec` |
| **skills**: the skills decision-records, golang-pro, golang-style, handoff and loom, and the Claude Code mods ask-box, loom-pane, panel-policy, session-band and status-table | [mad01/skills](https://github.com/mad01/skills) | `skills` (the skills only) | `/plugin marketplace add mad01/skills`, then `/plugin install <name>@skills` |
| **moon-kit**: the Go packages the tools share, such as config directories, doctor checks, build metadata and durable workflows | [mad01/moon-kit](https://github.com/mad01/moon-kit) | none, a library | in a Go module: `go get github.com/mad01/moon-kit` |
| **moon-webkit**: the web UI kit behind every service page, one palette, one header and a set of web components | [mad01/moon-webkit](https://github.com/mad01/moon-webkit) | none, a library | in a Go module: `go get github.com/mad01/moon-webkit` |

The releases cut here before each move stay on this repo's release page. A
machine that ran a tool from here needs the steps in its `<name>-moved-out`
note, under [docs/upgrade-notes/](docs/upgrade-notes/).

## License

BSD-3-Clause, see [LICENSE](LICENSE). No per-file headers; the root license
covers the repo.
