# How it fits together

Every component in this repo works standalone, and so does each tool that
[moved to its own repo](../README.md#tools-promoted-out-of-the-monorepo):
install one with mise and stop reading. This page is for the other path. It covers what the pieces add up to
when they run as a fleet, the vocabulary the recipes are written in, and the
order to roll it out. The step-by-step install lives in
[GETTING-STARTED.md](GETTING-STARTED.md); a worked private-config repo lives
in [`examples/dotfiles/`](../examples/dotfiles/).

## Why a fleet instead of a pile of tools

The components are designed around one idea. **You and your agent should work
against the same local data, and the connections between tools should fire
without anyone remembering to use them.** Standalone, each tool is a thing
you invoke. Together, they invoke each other.

A concrete session on a fully wired machine:

1. You open Claude Code in a repo. Before you type anything, belt's
   SessionStart hooks inject two things. One is the shared agent-memory index
   (facts you told any agent to remember, on any machine). The other is
   moondb's list of the files other sessions edited in this checkout that no
   commit has taken yet. A commit or reset then leaves their work alone.
2. The agent searches with `csl_search`, the same zoekt index you query in
   the browser at `csl.this`.
3. The agent slips into habit and runs a recursive grep instead. belt hands
   back the equivalent `csl_search` call with the pattern already
   translated. Not a lecture, a replacement.
4. The agent tries `git push origin main`. Denied, with the
   branch-and-push-upstream fix in the denial reason. It writes a doc that
   mentions an internal hostname into a public repo. Denied at the Write
   call; and had that slipped through, the suspenders pre-commit hook (same
   name derivation, same config) would have caught it at commit.
5. The agent posts a PR comment through an MCP server. belt nudges it once:
   run `humanizer_detect` before more text leaves the machine.
6. Every deny and every hint landed in the events timeline (`events.this`),
   so you can see what the guardrails actually did this week. `status.this`
   watches the services; `deps` scans the dependencies your repos pin;
   the agent publishes its findings as a briefing page you read at
   `present.this`.

None of that needed an instruction in a prompt. That is the pitch: prose
instructions get skimmed under context pressure; hooks, hints, and shared
services fire deterministically. Each connection is small, and they
compound.

## The three layers

```
thismoon (public)      components + recipes/: the code and how to install it
   ↑ consumed by
ralph (public)         the installer: reconciles machines against TOML recipes
   ↑ configured by
your config repo       machine-private wiring: secrets, hosts, hooks, overlays
(private)
```

The split between the bottom two layers is a rule, not a habit
([docs/adr/0006](adr/0006-recipe-layering-and-platform-deps.md)): thismoon's
recipes carry only what is portable: build, install, service registration.
Anything that names your machines, your internal checkouts, your MCP set, or
your agent settings lives in your own private repo as small companion
recipes layered on top. That is why the repo can be public while the setup
it describes is personal.

Three components are the platform's foundations rather than peers: **t-man**
runs every service as a launchd agent, **srtspec** ships `srt-run`, the
launcher that puts each one in its sandbox, and **d-man** gives each one its
`<name>.this` address. They are the only recipes anything else may hard
depend on across the source boundary. Each lives in its own repo with its
recipe beside it: [mad01/t-man](https://github.com/mad01/t-man),
[mad01/srtspec](https://github.com/mad01/srtspec) and
[mad01/d-man](https://github.com/mad01/d-man). A machine that runs
thismoon's service recipes adds the first two as recipe sources, named
`t-man` and `srtspec`, because the service recipes depend on them.

belt, csl, suspenders, worklog, humanizer and the general skills are peers
with repos of their own. Each is one more recipe source, and a machine takes
the ones it wants.

## The ralph vocabulary

The recipes are written in ralph's terms. Five of them carry the whole
model; ralph's own docs
([configuration](https://github.com/mad01/ralph/blob/main/docs/configuration.md),
[recipes](https://github.com/mad01/ralph/blob/main/docs/recipes.md)) have the
detail.

- **Recipe**: a `recipe.toml` declaring items to converge, packages to
  build, directories to create, files to symlink, hooks to run. thismoon
  ships one per component under `recipes/`.
- **Recipe source**: a `[[recipe_sources]]` stanza in your ralph config
  pointing at a git repo of recipes. ralph clones it to
  `~/.config/ralph/sources/<name>` and merges each recipe under the identity
  `<source>/<recipe>` (so this repo's present recipe becomes `thismoon/present`).
  With `ref = "main"` and `update = true`, merging to main is the deploy.
- **Item key**: the name of one item (`packages.present`,
  `builds.present_service`). Keys are global across all loaded sources, so a
  `depends_on` in one source can name an item another source defines.
  docs/adr/0006 allows that only onto the platform foundations: your private
  recipe may declare `depends_on = ["packages.t_man"]`, but not
  `depends_on = ["packages.suspenders"]`.
- **Wave**: coarse ordering. Lower waves complete before higher ones start.
  thismoon's recipes are all wave 0 so every binary exists before your
  wave-1 companion recipes wire things up to them; within a wave,
  `depends_on` orders items. The wave is the only ordering primitive that
  works across the public/private boundary, since cross-source `depends_on`
  is reserved for the foundations.
- **Profile**: a freeform label (`personal`, `work`) a machine declares in
  its git-ignored `~/.config/ralph/config.local.toml`, set with
  `ralph profile set`. A recipe or source listing profiles applies only on
  machines that carry one of them. thismoon's own recipes never list any:
  which of them run on a machine class is decided in your config (an
  override on `thismoon/<name>`) or in a profile-gated source's
  `overrides.toml`. Profiles answer "what kind of machine is this", and not
  only for ralph: agent-sync reads the same file for the `profiles` gates
  in its mods and servers files. belt never reads it. A machine class where
  direct pushes to main are fine gets a belt config with `git-push-main`
  disabled, rendered by your config repo (docs/adr/0010).
  **Set profiles before the first `ralph up`**: a machine
  with none silently skips every profile-gated recipe and source, and
  `ralph doctor` is the only thing that will tell you.

## The rollout, in order

Each step links to where it is actually documented; this list exists so the
order is written down somewhere.

1. **Install ralph** and run `ralph init`
   ([GETTING-STARTED.md](GETTING-STARTED.md), "The fleet with ralph").
2. **Create your private config repo** and point `ralph init`'s
   `dotfiles_repo_path` at it. Start from
   [`examples/dotfiles/`](../examples/dotfiles/); it is a working layout,
   not a sketch.
3. **Declare your profiles**: `ralph profile set personal` (or `work`, or
   both). This writes `config.local.toml`, which stays out of git.
4. **Add the thismoon, t-man, srtspec and d-man sources**, plus one for each
   other tool you want (the `[[recipe_sources]]`
   stanzas in your `config.toml`, shown in
   [GETTING-STARTED.md](GETTING-STARTED.md), step 3) and run **`ralph up`**.
   Everything builds from source into `~/code/bin`; services register with
   t-man. Without the `t-man` and `srtspec` sources, validation fails on the
   service recipes, since they depend on `packages.t_man` and
   `packages.srtspec`.
5. **The one sudo step**: write your `routes.toml` and register the d-man
   daemon ([GETTING-STARTED.md](GETTING-STARTED.md), step 6). Verify with
   `ralph doctor`, `t-man list`, and `status.this`.
6. **Layer your companion recipes**, one pattern at a time, each with a
   worked example in `examples/dotfiles/recipes/`. They cover the agent
   config agent-sync applies on every `ralph up`: `agent-config/` holds the
   Claude Code settings (with the hooks block that turns belt's guards and
   hints on), the mods, and which MCP servers your agent sees. They also
   cover the belt config (`claude-hooks/`), per-service config overlays and
   secrets.
7. **Give the agent its instructions**: adapt
   [`examples/dotfiles/CLAUDE.md.example`](../examples/dotfiles/CLAUDE.md.example)
   into your `~/.claude/CLAUDE.md`. It is an anonymized version of a real
   daily-driven file, the instruction-layer counterpart of everything
   above.

From then on: a change merges to main in thismoon or a tool's own repo, the next `ralph up`
rebuilds it, t-man restarts the service. Verify with the component's
`/version` endpoint; ralph can report ok while an old binary keeps running.

## The guardrail pair: belt and suspenders

The two live in [mad01/belt](https://github.com/mad01/belt) and
[mad01/suspenders](https://github.com/mad01/suspenders).
Both exist because of the same retrospective: a session pushed straight to
master, and internal names reached `git commit` twice before anything caught
them. They cover the same risks at different moments:

| | belt | suspenders |
|---|---|---|
| Sits at | the agent session (Claude Code hooks) | git (pre-commit hook) |
| Blocks | risky tool calls before they run | secrets and internal names before they commit |
| Sees | only what the agent does | everything that reaches git, human edits included |
| Reference | [docs/hooks.md](https://github.com/mad01/belt/blob/main/docs/hooks.md) | [README](https://github.com/mad01/suspenders#readme) |

Each tool reads only its own config (docs/adr/0010), but the two
internal-name sections share one shape and one derivation. Both build the
blocked set from your checkouts rather than enumerating names in a file (a
list of internal names would itself be the leak). So identical config blocks
produce identical block lists. The extra words and the allowlist can sit in
one names file that both configs include (docs/adr/0016). belt is the early,
agent-only layer; suspenders is the backstop that also covers you. Two
things to know going in: belt's hooks do nothing until your settings
register them (step 6 above). Both name guards ship with nothing to match
until you configure their sections: belt's `internal_names` and suspenders'
`guard:`. Both layers also ship a documented escape ladder (override
switches, allowlists, per-repo files, kill switches) in the two references
above. That is because a guard you cannot get past when it is wrong teaches
you to bypass the right blocks too.

## The memory stack

Three stores, one question each. Hooks prompt every one of them; none depend
on remembering to use them.

- **agent-memory**: durable facts about *you*, portable across agents and
  machines (a git repo of one-fact files). belt injects its index at session
  start.
- **worklog**: where a *task* stands, keyed by ticket or topic rather than
  directory, so a fresh session can resume mid-task.
- **events**: what actually *happened*. Every guard deny, every hint, every
  service's audit trail, queryable on one timeline.

Claude Code's own auto memory, the `/handoff` skill's bridge documents and
moondb's edit history sit beside these three. [MEMORY-STACK.md](MEMORY-STACK.md)
covers all six: which store gets which fact, how each is read and written, and
the hook behind each.

## Skills

Agent skills load on demand in Claude Code and Codex. A recipe symlinks each
one into `~/.claude/skills` and `~/.agents/skills`, so a provisioned machine
has them in every session. Invoke one by name (`/present`) or let the agent
load it when a task matches its description. Two ship in `skills/` here; the
rest come from their own sources.

| Skill | Use it when | Needs | Ships from |
|---|---|---|---|
| `present` | a work summary or research result deserves a readable briefing page | the present service running | this repo |
| `upgrade-note` | a change needs an action on machines that already run the tools | nothing | this repo |
| `decision-records` | a design decision needs one record in `docs/adr/` and a pointer from the code | nothing | [mad01/skills](https://github.com/mad01/skills) |
| `golang-pro` | Go concurrency, generics, profiling, or gRPC needs specialist depth | nothing | mad01/skills |
| `golang-style` | writing or reviewing Go in this codebase's idiom | nothing | mad01/skills |
| `handoff` | a session ends mid-task and the next one starts cold | nothing | mad01/skills |
| `loom` | several sessions work one repo in parallel, each in its own git worktree | nothing | mad01/skills |
| `worklog` | a long task needs checkpointing across sessions | the worklog MCP registered | [mad01/worklog](https://github.com/mad01/worklog) |
| `humanizer` | text needs a pass for AI-writing patterns before it goes out | the humanizer MCP registered | [mad01/humanizer](https://github.com/mad01/humanizer) |

The skill is the workflow; the MCP server is its hands. Without the backing
MCP a skill still loads, but its tool-backed steps have nothing to call;
MCP registration is machine-private wiring (step 6 above).

## Where to go next

- [GETTING-STARTED.md](GETTING-STARTED.md): the install walkthrough both
  for one tool and for the fleet.
- [`examples/dotfiles/`](../examples/dotfiles/): the private-repo layout,
  every overlay pattern worked, and the example global CLAUDE.md.
- [belt's docs/hooks.md](https://github.com/mad01/belt/blob/main/docs/hooks.md): every guard
  and hint in depth.
- [MEMORY-STACK.md](MEMORY-STACK.md): the memory stores, how each reaches a
  session, and which one a new fact belongs in.
- [docs/adr/0006](adr/0006-recipe-layering-and-platform-deps.md): why the
  public/private split is a rule;
  [belt ADR-0001](https://github.com/mad01/belt/tree/main/docs/adr):
  why hints advise instead of deny.
- [RELEASING.md](RELEASING.md): per-component releases, for the
  non-fleet path.
