# ADR-0063: flows sandboxes each step under its workflow's grant, not itself

**Date:** 2026-12-12
**Status:** Accepted

**Scope:** `services/flows` (`internal/config/grant.go`,
`internal/app/sandbox.go`, the step launch in `internal/flow`, the doctor's
sandbox checks) and `recipes/flows`. Amends ADR-0006, ADR-0027 and
ADR-0062.

## Context

flows serve ran inside srt with one set of grants. Every step it started
was its child, so every step of every workflow got the same access: the
sum of what any step needed. A step that needed one host or one
directory widened all of them. The owner's only way out was a marker file
that ran serve, and so every step, without srt on that machine.

A sandboxed process cannot give a child more than it has itself. So a
serve inside srt cannot start a step with a grant it lacks. A wide outer
sandbox with a narrower one per step was turned down. The inner srt's proxy
would have to reach hosts through the outer one, which was not tested and
srt does not document. And the outer sandbox would still be the sum of all
grants. A second agent that launches steps for a sandboxed serve was turned
down too: it adds a "run this command" channel, and serve already is the
process that starts commands.

## Decision

- **serve runs outside srt.** Its manifest says `sandbox: none`, with that
  reason. serve stops at start in three cases: `SRT_RUN` is in its own
  environment (an old registration); a workflow is sandboxed and `srt-run`
  is not an executable on its PATH; or it cannot write a settings file.
- **Each step runs in its workflow's sandbox.** `config.Load` renders one
  srt settings file per sandboxed workflow through `access.Render`, labelled
  `flows.<workflow>`. serve writes them to
  `<state>/sandbox/flows.<workflow>.json` (owner only) at every start and
  removes the rest. A step starts as `srt-run <settings> /usr/bin/env
  PATH=<serve's PATH> <argv>`, with serve's environment less
  `SRT_RUN_ALLOW_DOMAINS` and `SRT_RUN_LABEL`.
- **The default is tighter than before.** With no grant a step reads
  `~/code/bin` and the config dir, writes the temp dirs, and reaches
  loopback. It no longer reads or writes the state dir. A `grant` adds
  hosts, reads and writes for every step of one workflow and no other.
- **The config dir is the trust boundary.** Whoever can write it, or a
  file it links to, decides what runs and what it reaches. A write grant
  is trust in the workflow that gets it, and the config author decides
  which workflow gets one.
- **The never-lists refuse the known ways a write grant can change what
  later runs.** They guard against mistakes and cannot be complete: they
  name places, and a tool may load code or settings from a place no list
  names. The load (`grant.go`) refuses a write grant that reaches:
  - tool dirs: every directory on PATH and where its links lead, and the
    install prefix of each. Outside the home directory that is the whole
    prefix, and Homebrew's and the system's are named always. Inside it,
    that is the prefix's `etc`, `lib`, `libexec`, `pkg` and `share`. The
    app dirs and `/Users/Shared` count here too;
  - the service's own dirs: the config, workflows, state and settings
    dirs, and the dir each config file really lives in;
  - shell and tool settings: each dot entry of the home directory, and
    the dir each link among the dot entries leads to, three levels down;
  - commands of steps: a path at or above the command of any step.

  Every step writes the temp dirs. So when a workflow is sandboxed, the
  load also refuses the service's own dirs inside them, and a step
  command inside them in any workflow, `sandbox = "off"` ones included. A
  code file planted in any of these places would run in later steps of
  every workflow. A tool may also find code by its own rules: a module
  dir, a virtual environment, a script passed as an argument. Keeping
  those out of a write grant stays the author's job.
- **`sandbox = "off"` per workflow** runs that workflow's steps with all
  the access of the user serve runs as. It replaces the marker file, and
  the other workflows stay sandboxed. A grant beside it is a load error.
- **Loopback stays open, and serve authenticates nothing on it.** The
  owner accepted this risk. The default settings allow a connection to
  every port on loopback and a listener on any port and interface, so the
  risk covers every local service, not only flows. A step of a tightly
  granted workflow can start a run of a widely granted one with input it
  picks. It can also send a value to a wait, or cancel a run. Commands
  are fixed in the config, so a widely granted workflow must treat its
  input as untrusted data. A step can also call any other local service,
  and through it reach hosts or files its own sandbox denies. No token was
  added, and no port list.

## Consequences

- Each running step costs a launch of about 0.1 s and one bun process of
  about 46 MB while it runs.
- serve's own bugs are not contained: it reads and writes as its user.
  What stands in for its lost sandbox: it listens on loopback only, it
  refuses a Host that is not a loopback name with its port and a
  cross-origin request that changes state, and the load-time never-lists
  refuse the known ways a step's grant reaches what serve runs and trusts.
- The settings are a runtime render. `srtspec verify` does not see them;
  `flows doctor` does (`grants-applied`, `sandbox-launches`).
- A write grant is checked against each step's command, not against a
  script a step passes as an argument (`["sh", "~/x/job.sh"]`). A grant that
  can write that script's directory lets one step change what a later one
  runs. Scripts belong in the config dir, which no grant may write.
- The load finds a tool's install prefix from where the tool sits on
  PATH, not from what it loads. A tool may find modules by its environment
  or its own convention: a `GOPATH` whose `bin` is not on PATH, a
  `node_modules` in a parent of a script's directory, a virtualenv. Such a
  dir is refused only when another rule covers it, as the dot entries and
  `~/Library` do for most.
- The load walks the dot entries of the home directory three levels down
  for links, reading at most 10000 entries in one directory and 50000 in
  all. Past either cap it takes no write grant, and its error says why. A
  link deeper down, or in a dir serve cannot read, is not seen.
- A later change may narrow loopback to the local ports a workflow names,
  which is the fix for the local-service risk.
- The expansion layer `~/.config/srt/flows.<workflow>.local.json` still
  widens a workflow by its label at launch. A need belongs in the grant.
- A token on the API, a grant per step, or a step that must reach a secret
  it cannot name by path is the reason to revisit this.
