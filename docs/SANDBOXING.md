# Sandboxing third-party code with srt

Some processes in the fleet run third-party package code: a PyPI engine, a
go-installed binary, a Model Context Protocol (MCP) server. Each one runs
under [anthropics/sandbox-runtime](https://github.com/anthropics/sandbox-runtime)
(srt), so a poisoned dependency can't read secrets or exfiltrate data. This
page covers why srt, the launch pattern, how a process declares its access,
how it stays reconciled through ralph, and how to triage denials.

## Sandbox a new process

The whole job, in the order it happens. Each step links to the section
that explains it.

1. **Declare what it may reach.** A component adds `spec.access` to its
   `service-info.yaml`. A recipe directory with no component, such as an
   MCP server a consuming repo registers, adds a standalone `access.yaml`.
   Start minimal: `sandbox: srt`, `listen` with the port for a service,
   `reads: [~/code/bin, workdir]`, `writes: [workdir, temp]`, no `egress`.
   Add `local: [events]` if it posts to events, `tls: true` for a Go
   binary that makes TLS calls, `egress` only for hosts every machine
   uses, and the literal `via SRT_RUN_ALLOW_DOMAINS` for a host that
   differs per machine. Comment each root with why the process needs it.
   ([Declaring access](#declaring-access))
2. **Render the settings.** `make sandbox-settings` here, or
   `srtspec render <manifest> -o recipes/<dir>/<label>.srt.json` in a
   consuming repo. The renderer refuses a `*` host, a lifted `~` deny and
   a write into `~/.config/srt`. Never edit the JSON; `srtspec verify`
   fails CI on drift.
   ([Render, check, generate, verify](#render-check-generate-verify))
3. **Link it into place.** A `[dotfiles.<name>_srt_settings]` item
   symlinks `<label>.srt.json` to `~/.config/srt/<label>.json`, with no
   profile gate: one file serves every machine. The file name is the label
   sandbox-watch attributes denials by.
   ([Everything through ralph](#everything-through-ralph))
4. **Launch through srt-run.** A t-man service names
   `~/code/bin/srt-run <settings> <command...>` as its program in a
   `run = "always"` hook, with `--extra-log sandbox=...` so `t-man logs`
   finds the denial ledger. An MCP server gets a wrapper: resolve secrets
   outside the sandbox, derive the per-machine host into
   `SRT_RUN_ALLOW_DOMAINS`, `cd /`, `env -i` with an allow-list, exec
   `srt-run`. Register the wrapper and keep it executable with a chmod
   hook. ([The pattern](#the-pattern),
   [Sandboxing a t-man service](#sandboxing-a-t-man-service))
5. **Probe, then widen only what a denial shows.** Start it, exercise every
   path (a request, a write, the egress call), and read the ledger with
   `sandbox-audit.sh ledger <label>` or `t-man logs <name> --source
   sandbox`. Each ALERT line names the operation and the target. A read
   through a symlink fails until its target is in `reads` too.
   `srtspec explain <label>` prints the effective policy with the layer
   each entry came from. ([Triaging a denial](#triaging-a-denial))

Rules every manifest and wrapper follow, each explained further down:

- Hosts that differ per machine come from the wrapper, never the manifest
  ([Machine-specific hosts](#machine-specific-hosts)).
- Name hosts. `*` and `*:port` are refused everywhere.
- No sandbox may write `~/.config/srt`, and no settings file sits under
  any sandbox's `allowWrite`
  ([Settings live outside every allowWrite](#settings-live-outside-every-allowwrite)).
- Secrets never enter the sandbox: the wrapper resolves them and passes
  only what the process needs ([The pattern](#the-pattern)).
- A symlink reads only when its target is allowed too. A target only one
  machine has goes in that machine's expansion layer
  ([The machine-local expansion layer](#the-machine-local-expansion-layer)).
- List `temp` in `writes` for anything that writes temp files
  ([Gotchas](#gotchas)).
- A process srt can't confine is left out, never forced, and says so with
  `sandbox: none` or `sandbox: seatbelt` plus a reason
  ([The legacy path](#the-legacy-path-a-seatbelt-profile-under-t-man)).

[`examples/dotfiles/recipes/mcp-sandbox/`](../examples/dotfiles/recipes/mcp-sandbox/)
is a complete worked example for a consuming repo: the manifest, its
render, the wrapper, and the agent-sync drop-in that registers the server.
The mise pins for srt and bun sit beside it in
[`examples/dotfiles/recipes/mise/`](../examples/dotfiles/recipes/mise/).
[`examples/dotfiles/recipes/agent-shell/`](../examples/dotfiles/recipes/agent-shell/)
is the same for a coding agent's shell tool
([Sandboxing an agent's shell](#sandboxing-an-agents-shell)).

## Why srt

srt replaced hand-written seatbelt profiles (`*.sb` files run with
`sandbox-exec`). On macOS it still enforces through seatbelt: it generates a
profile from a JSON settings file and runs the command under it. What
changed:

- Egress by hostname. srt routes network traffic through local HTTP and
  SOCKS proxies that check `network.allowedDomains`. A raw seatbelt profile
  can only filter by port, so "HTTPS to GitHub" used to floor out at
  "outbound `:443` to anywhere".
- Generated profiles. The settings file says what to allow. srt writes
  the profile language, including the system baseline that dyld and the
  system frameworks need.
- One JSON file per process. Each sandboxed process gets one settings
  file. There is no shared profile to keep in step.
- Maintained upstream. srt is the sandbox Claude Code uses for its own
  shell, so a macOS change that breaks it gets fixed there, not in our
  profiles.

The srt CLI comes from mise (`npm:@anthropic-ai/sandbox-runtime`, declared
in the consuming repo's mise config).

## The pattern

Three pieces, split along the recipe layering in
[docs/adr/0006](adr/0006-recipe-layering-and-platform-deps.md):

1. `srt-run`, shipped here by the srtspec recipe as `~/code/bin/srt-run`
   ([`recipes/srtspec/srt-run.sh`](../recipes/srtspec/srt-run.sh)): a shim
   that execs `srtspec run` ([`tools/srtspec`](../tools/srtspec/)). Usage:
   `srt-run <settings-file> <argv...>`. It expands a leading `~` in the
   settings path, merges the machine's layers into a copy srt reads, finds
   srt through the mise shims dir, sets the child's `TMPDIR`, and runs
   `srt --settings <abs> -- env SRT_RUN=<label> <argv...>`, with srt itself
   under bun when one is installed ([bun or node](#bun-or-node)). The label
   is the settings file's name (`~/.config/srt/present.json` gives
   `present`); `SRT_RUN_LABEL` overrides it. Exit 2 is a usage error, 127 a
   missing srt or runtime, 1 a refused layer.
2. The settings file, `~/.config/srt/<label>.json`, rendered from the
   process's access manifest (see [Declaring access](#declaring-access)).
   A file that is the same on every machine ships beside its service's
   recipe here. One that differs per machine ships from the consuming repo
   as a machine-private overlay
   ([docs/adr/0006](adr/0006-recipe-layering-and-platform-deps.md)). srt
   fails closed: a missing or invalid file exits 1 and the command never
   runs.
3. A wrapper script that the MCP registration or t-man service runs. It
   resolves secrets outside the sandbox, runs `cd /`, scrubs the environment
   with `env -i` and an allow-list, and execs `srt-run`.

The wrapper exists because neither an MCP registration nor a launchd plist
can express the whole launch:

- The MCP client spawns servers from the session cwd, which may sit inside
  a read-denied subtree. `getcwd()` there fails with EPERM (operation not
  permitted) before `main` runs, so the wrapper does `cd /` first.
- The sandbox can't filter environment variables, so the wrapper is the
  only place to keep shell secrets out. It resolves secrets before the
  launch: a GitHub MCP wrapper runs `gh auth token` outside the sandbox, so
  the keychain stays unreachable inside it. Then `env -i` passes only what
  the process needs.

[`recipes/present/present-mcp-sandbox.sh`](../recipes/present/present-mcp-sandbox.sh)
is the full version, with config and sharing secrets passed through.
[`examples/dotfiles/recipes/mcp-sandbox/`](../examples/dotfiles/recipes/mcp-sandbox/)
is the consuming-repo version for a third-party server: the manifest, its
render, the wrapper that hands the GitHub host to `srt-run`, and the
agent-sync drop-in that registers it.

t-man services run `srt-run` as their program, with or without a wrapper
in front of it. See [Sandboxing a t-man service](#sandboxing-a-t-man-service).

### bun or node

srt is a node CLI, and its process stays up beside the command for the
command's whole life. It hosts the HTTP and SOCKS proxies that enforce
`allowedDomains` and forwards signals, so each sandboxed process costs one
extra runtime process. bun runs the same JS in less memory. Resident size
of the srt parent, with srt 0.0.81 on macOS, for one sandboxed `sleep`
after five proxied requests:

| Runtime | Parent RSS |
|---------|------------|
| node 24 | about 83 MB |
| bun 1.4.4 | about 48 MB |

`SRT_RUN_RUNTIME` picks `bun` or `node`. Unset, `srt-run` uses bun when it
finds one, in mise's installs dir first and then on `PATH`, and node
otherwise. bun, like srt, is a mise tool the consuming repo declares. Each
launch prints `srt-run: <label> runtime <bun|node>` to stderr, so a
service's stderr log names the runtime it started under.

Under bun, `srt-run` runs srt's `dist/cli.js` itself, because the npm bin
wrapper execs node. It asks `mise which srt` for the bin the pin selects
and follows it to the package. When it can't find `cli.js`, the launch
stops with exit 127, and `SRT_RUN_RUNTIME=node` goes back to the wrapper.
bun runs with `--no-env-file` and `--config=/dev/null`. By default it loads
`.env` and `bunfig.toml` from the cwd, and a `bunfig.toml` preload would run
a project's code in the unsandboxed parent. `--no-install` keeps it from
fetching a package that is missing. `BUN_RUNTIME_TRANSPILER_CACHE_PATH=0`
turns off bun's transpiler cache (bun's cache folder, `~/Library/Caches/bun`
on macOS unless `XDG_CACHE_HOME` moves it), set
over any value the caller had, so a cache entry a sandbox wrote never runs
in the parent. srt passes its environment on, so the confined command gets
the setting too.

The policy and the denial tag don't depend on the runtime, since srt's own
JS builds both. Under bun, an allowed host answers 200 through the proxy and
any other host gets nothing. Denials keep their `SRT_RUN` label in the
ledger, a SIGTERM to the parent ends the command, and exit codes and stdio
pass through.

### Settings live outside every allowWrite

A settings file must never sit where a sandbox can write, its own or any
other. present may write its page store under `~/.config/present`; a policy
file there could be rewritten by the process it confines, and it would load
on the next launch. A symlinked policy is no safer in a writable directory,
since the link itself can be swapped. So every settings file lives in
`~/.config/srt/`, which no fleet sandbox may write, and so does the link
target if the consuming repo symlinks it from a checkout. flows is the one
exception: serve writes each workflow's settings into its own state dir,
which no workflow's grant may reach
([flows: each step in its own sandbox](#flows-each-step-in-its-own-sandbox)).

### Machine-specific hosts

The settings file holds the static policy. A host that differs per machine,
such as present's shared instance or an LLM proxy, comes from the wrapper's
own inputs at launch instead. Its manifest says so with the literal egress
entry `via SRT_RUN_ALLOW_DOMAINS`, which renders nothing. The wrapper exports `SRT_RUN_ALLOW_DOMAINS`
(comma-separated `host[:port]`), and `srt-run` merges it into
`network.allowedDomains`. The merged copy goes to
`~/.config/srt/merged/<label>.json` (mode 600, rewritten every launch) and
srt reads that. A host the launcher cannot parse, or a failed merge, stops
the launch. present's wrapper derives the host from `PRESENT_SHARED_URL`, so
its static file keeps `allowedDomains` empty. Never use `*`: srt 0.0.81
rejects a bare `*` or `*:443`, and `srt-run` refuses one in the variable.
Anything else a machine adds goes in the
[expansion layer](#the-machine-local-expansion-layer), which srt-run merges
in the same step.

### The legacy path: a seatbelt profile under t-man

srt's settings have no key for some sandbox classes. speak-tts needs
`iokit-open` to reach Metal for its MLX engine, so it keeps a hand-written
seatbelt profile run by t-man's `--sandbox-profile` flag
([`config.md` in mad01/t-man](https://github.com/mad01/t-man/blob/main/config.md)). Use this path only
when srt can't express what the service needs, and say so in the manifest
with `sandbox: seatbelt` and the reason. Tag every deny rule in the
profile with `(with message "SRT_RUN=<label>")`. The log then appends the
marker to each denial, and `sandbox-watch` attributes it like an srt
process. t-man hashes the profile's content, so editing it and re-running
`ralph up` re-renders the plist and restarts the service.

## Declaring access

Every sandboxed process declares what it may reach in an access manifest
beside its code. The srt settings file is rendered from the manifest and
never edited by hand: the YAML is what a reviewer reads, the JSON is what
srt enforces
([docs/adr/0027](adr/0027-access-manifest-source-of-truth.md)). The
[`srtspec`](../tools/srtspec/CLAUDE.md) tool renders it, and the schema
lives in [`kit/access`](../kit/access/access.go).

### The manifest

A component declares it as `spec.access` in its `service-info.yaml`. events
serve, for example:

```yaml
spec:
  access:
    sandbox: srt
    workdir: ~/.local/share/events
    listen: 7430
    reads: [~/code/bin, workdir]
    writes: [workdir, temp]
```

A recipe directory with no component, such as an MCP server's settings in
the consuming repo, holds the same block as a standalone `access.yaml`:

```yaml
# recipes/claude-mcp/access.yaml
sandbox: srt
label: github-mcp
egress: [via SRT_RUN_ALLOW_DOMAINS]
reads: [~/code/bin]
writes: [temp]
tls: true
```

| Field | Meaning | Renders to |
|---|---|---|
| `sandbox` | `srt`, `seatbelt` or `none`. Required. | Only `srt` renders a file. |
| `reason` | Why the process isn't under srt. Required for `seatbelt` and `none`. | Nothing. |
| `label` | The srt-run label. Defaults to the component name, or to the directory name for an `access.yaml`. | The file name, `<label>.srt.json`. |
| `workdir` | The process's own state directory. | The `workdir` symbol's value. |
| `listen` | The loopback port it serves on. | `network.allowLocalBinding: true` |
| `local` | Loopback peers it calls, by name (`events`). | `network.allowLocalBinding: true` |
| `egress` | External hosts: `host`, `*.domain` or `host:port`. A host that differs per machine is the literal `via SRT_RUN_ALLOW_DOMAINS`. | `network.allowedDomains`. The literal renders nothing. |
| `reads` | Paths carved out of the `~` read deny. | `filesystem.allowRead` |
| `writes` | Paths it may write. | `filesystem.allowWrite` |
| `tls` | It checks TLS certificates in-process, as Go binaries do. | `enableWeakerNetworkIsolation: true` |
| `deny` | Extra read denies under the `reads` roots. | `filesystem.denyRead`, after `~` |
| `extra` | Raw srt settings for anything the fields can't say. | Merged last: objects merge, lists union, scalars override. |

`reads` and `writes` take two symbols: `workdir`, and `temp` for
`/private/tmp` and `/private/var/folders`. Paths start with `/` or `~/`;
globs work. Write `temp` wherever the process writes temp files, even
though the render adds both roots anyway: the manifest is documentation
first. `extra` is the escape hatch for keys such as `allowAppleEvents`,
`allowPty` or `network.allowMachLookup`.

### The fleet default

Every render starts from the same floor: `denyRead: ["~"]`, both temp roots
in `allowWrite`, and empty `allowedDomains`, `deniedDomains` and
`denyWrite`. `allowLocalBinding` is on only when `listen` or `local` is
set. After `extra`, the renderer checks the result still holds three
invariants. No `*` or `*:port` host, `~` stays read-denied, and no write
reaches `~/.config/srt` or the ralph sources cache. A manifest that breaks
one doesn't render. The decoder is strict, so a misspelled field fails
instead of silently dropping a deny. A `~/` deny that sits under no `reads`
root is refused as a likely typo, since `~` already covers it.

### Render, check, generate, verify

```bash
srtspec render services/events/service-info.yaml        # JSON to stdout
srtspec check services/events/service-info.yaml recipes/events/events.srt.json
make sandbox-settings                                    # render every manifest in the repo
make sandbox-verify                                      # the CI gate; srtspec verify . elsewhere
```

`make sandbox-settings` runs `srtspec generate`. It renders a component's
manifest to `recipes/<component dir>/<label>.srt.json`, and an
`access.yaml` into the directory it sits in. Output is deterministic:
sorted keys, list entries in manifest order, two-space indent.

`make sandbox-verify` runs `srtspec verify`, the gate CI runs. It writes
nothing and prints one line per check. It fails when a committed settings
file is not its manifest's render byte for byte. It also fails when a
`recipes/*/*.srt.json` has no manifest, and when a `<label>.local.json` kept
beside a recipe does more than widen. So neither a hand edit to a settings
file nor a manifest change without its render can merge. A consuming repo runs `srtspec verify .`
over its own recipes the same way. `check` compares one pair by meaning,
ignoring key and list order, and exits 1 with a diff on drift.

### The machine-local expansion layer

Some machines need more than the shipped policy: another code root, a
cache, a host only that machine talks to. That goes in
`~/.config/srt/<label>.local.json`, never in the manifest. srt-run merges it
at launch, together with `SRT_RUN_ALLOW_DOMAINS`, into
`~/.config/srt/merged/<label>.json`. The layer may only widen. It can:

- add to `network.allowedDomains`, `network.allowMachLookup`,
  `network.allowUnixSockets`, `filesystem.allowRead` and
  `filesystem.allowWrite`;
- set `network.allowLocalBinding` or `enableWeakerNetworkIsolation` to
  `true`.

```json
{
  "_comment": "moondb on this machine also blames files in ~/notes",
  "filesystem": { "allowRead": ["~/notes"] }
}
```

Anything else makes srt-run exit 1 before srt starts, naming each problem.
That covers any other key, and an allow that undoes a deny: one equal to a
deny entry, or `~` itself. It also covers a write that reaches
`~/.config/srt` or the sources cache, and a `*` or `*:port` host. Invalid
JSON or a failed merge stops the launch as well. The layer lives in
`~/.config/srt`, which no sandbox may write.

A config file reached through a machine-specific symlink is the common
case. srt matches resolved paths, so the manifest's path alone does not
cover a link whose target only one machine has. That target goes in the
machine's layer. speak-web is the worked example: its manifest reads
`~/.config/speak/config.yaml`, and a consuming repo that links that file
from its own checkout also ships `speak-web.local.json` with the target:

```json
{
  "_comment": "~/.config/speak/config.yaml links into the dotfiles checkout",
  "filesystem": { "allowRead": ["~/code/dotfiles/speak/config.yaml"] }
}
```

Without it speak-web starts, but every read of the config fails with
`operation not permitted`. speak logs that error at startup together with
the layer file to add.

### Explain

`srtspec explain <label>` prints the policy a launch would get. Each row is
one entry with the layer it came from: `base` (the settings file), `local`
(the expansion layer) or `env` (`SRT_RUN_ALLOW_DOMAINS`, read from the
calling shell). Where `srtspec run` would refuse to launch, explain says
why and exits 1. The two commands merge through one package, and both run
the cases in
[`recipes/srtspec/testdata/srt-local`](../recipes/srtspec/testdata/srt-local).

### srt keys

What the renderer writes, for reading a render or writing `extra`. srt
requires all four `filesystem` lists and both domain lists, even when empty.
`~` expands inside the file. A `_comment` key is accepted.

| Key | Effect |
|---|---|
| `network.allowedDomains` | Hosts the proxies let through, as `host` or `host:port`, wildcards allowed. Empty means no network. |
| `network.allowLocalBinding` | Allows binding local ports and connecting to localhost, which the fire-and-forget POST to events on `127.0.0.1:7430` needs. |
| `network.allowMachLookup` | Extra mach services to reach. A trailing `*` matches a prefix. |
| `filesystem.denyRead` / `allowRead` | Reads are allowed except under `denyRead`; `allowRead` carves exceptions back out. The most specific rule wins. Globs work. |
| `filesystem.allowWrite` / `denyWrite` | Writes are denied except under `allowWrite`, minus `denyWrite`. |
| `enableWeakerNetworkIsolation` | Adds `com.apple.trustd.agent`, which Go binaries need for TLS certificate checks. |
| `allowAppleEvents` | Lets the process send Apple Events. Off by default. |
| `allowPty` | Lets the process open a pseudo-terminal. |

The temp roots are in every render because `srt-run` points the child's
`TMPDIR` at the caller's temp dir or `/private/tmp`, and srt doesn't allow
that dir on its own.

Settings are read at spawn time. After a manifest change, render, then
restart the process: a new agent session or `/mcp` reconnect for an MCP
server, `t-man restart` for a service. After editing an expansion layer,
only the restart is needed.

## Reads policy

Deny `~`, then allow what the process needs. A secrets blocklist can never
be complete, so the default is the whole home directory off. A typical
allow-list is `~/code/bin` for the binary plus the process's own state
directory.

A process that reads source (humanizer scanning docs, say) gets the code
roots back in `reads`. Secret files live inside those roots too, so add
nested denies under them:

```yaml
reads: [~/code]
deny:
  - ~/code/**/.env
  - ~/code/**/.env.*
  - ~/code/**/*.pem
  - ~/code/**/*.key
```

They render after `~` in `denyRead`. The nested denies are more specific
than the `~/code` allow, so they win.
Anchor them under `~/`: a bare `**/.env` resolves against the working
directory, and the wrapper's `cd /` makes that a different tree from the
one you meant.

## Everything through ralph

`ralph up` reconciles every sandbox artifact; nothing is manual-only. For a
new sandboxed process, confirm:

- The process declares an access manifest, and the settings file is its
  render, committed in the recipe dir that links it to
  `~/.config/srt/<label>.json`. That is the service's recipe here when the
  file is the same on every machine, and the consuming repo's otherwise.
  `make sandbox-verify` passes. Its `srtspec verify` requires `spec.access`
  on every component whose recipe registers a t-man service. It reads the
  shell in the recipe directory, so a registration in a Makefile that a
  `source = "make"` package runs, or behind a `{{vars.*}}` path, needs the
  manifest confirmed by hand. It doesn't check MCP wrappers that exec `srt-run`. When this repo renders the
  settings file a wrapper names, a manifest here already backs it, and
  `verify` checks that render. Otherwise the consuming repo owns the
  manifest, as it does for the humanizer and present MCP servers, and
  `srtspec verify` here can't see it.
- Neither `~/.config/srt` nor the link's target is under any settings
  file's `allowWrite`. This prints every entry that covers the directory,
  and should print nothing:
  `jq -r '.filesystem.allowWrite[]' ~/.config/srt/*.json | grep -xE '~/?|~/\.config(/srt.*)?/?'`
- The wrapper lives beside it, referenced only by `~`/`$HOME`-portable
  paths, and a chmod hook (`run = "always"`, idempotent) keeps it
  executable.
- MCP registration flows from the consuming repo's agent-sync server set
  (the base `servers.json` or a `servers.d/` drop-in) through
  `agent-sync mcp sync`, never a hand-run `claude mcp add`.
- A `run = "always"` recipe hook registers each t-man service with
  `srt-run`, or a wrapper that execs it, as its program, never a one-off
  `t-man add`. The service also gets
  `--extra-log sandbox=$HOME/.local/share/speak/logs/sandbox-denials.log`,
  so `t-man logs <name> --source sandbox` finds the denial ledger.
- Nothing to add to `sandbox-watch`. It attributes denials by the
  `SRT_RUN` label, so a new process is covered the moment it launches
  through `srt-run`. A legacy seatbelt profile is covered once every deny
  rule carries the marker.
- Acid test: a fresh `ralph up` on a clean machine reproduces the posture.

## Sandboxing a t-man service

A first-party service under t-man runs through the same launcher. The
registration names `srt-run` as the program, then the settings path, then
the original command:

```bash
t-man add --name events \
  --extra-log sandbox=$HOME/.local/share/speak/logs/sandbox-denials.log \
  -- $HOME/code/bin/srt-run $HOME/.config/srt/events.json \
  $HOME/code/bin/events serve --port 7430 --workdir $HOME/.local/share/events \
  --per-source-cap 2500
```

events, moondb, present serve, deps, status and speak-web run this way.
flows does not: it runs outside srt and starts each step of a workflow in
a sandbox of its own
([flows: each step in its own sandbox](#flows-each-step-in-its-own-sandbox)).
What carries over to the next one:

- **The label is the service name.** The settings file's name gives the
  label, and it matches the t-man name. present serve is the exception: its
  label is `present-serve`, because the MCP server already uses `present`.
- **Generic settings ship beside the recipe.** When nothing in them differs
  per machine, the service declares `spec.access` in its `service-info.yaml`
  and `make sandbox-settings` renders `recipes/<svc>/<label>.srt.json`,
  linked to `~/.config/srt/<label>.json` by a `[dotfiles.<svc>_srt_settings]`
  item. `recipes/srtspec/srt-settings-test.sh`, part of `make test-recipes`,
  checks every shipped file and its wiring.
- **A wrapper only when there is something to resolve.** launchd starts an
  agent in `/` with a small environment, so the cwd and env reasons for an
  MCP wrapper don't apply. A service that needs a secret or a
  machine-specific host keeps a launcher that resolves them outside the
  sandbox and then execs `srt-run`. `recipes/present/present-serve.sh` reads
  the sharing config and hands the shared host to `srt-run` that way.
  `recipes/speak/speak-serve.sh` exports only the provider's key from the
  secrets file and hands over the provider's host, and
  `recipes/deps/deps-serve.sh` puts mise's go on the child's `PATH`.
- **Ordering.** ralph links every dotfiles item before any build or
  package runs, so the settings link and `~/code/bin/srt-run` exist before
  the registration hook. ralph's `depends_on` accepts only `builds.` and
  `packages.` keys, so the hook depends on `builds.srtspec_chmod_srt_run`,
  which keeps `srt-run.sh` executable, and on `packages.srtspec`, the
  binary the shim execs. Both are the srtspec recipe's, which sits in wave 0
  with the services for that reason.
- **Start minimal.** `listen` with the port (and `local: [events]` if it
  posts to events), `reads: [~/code/bin, workdir]`, `writes: [workdir,
  temp]`, no `egress`. Add only what a probe shows the service needs.

Four services stay outside srt: csl-web, sandbox-watch,
[d-man](https://github.com/mad01/d-man) and flows serve. The ADR amendments in
[docs/adr/0006](adr/0006-recipe-layering-and-platform-deps.md) record why.
Their components say so with `sandbox: none` and the reason.

### A service from a mise install

The same launch works for a binary that mise installed, with no recipe and
no checkout. `srtspec run` is the launcher that `srt-run` execs, the
rendered settings come from this repo, and one layer file names where the
binary lives. events is the example; the other sandboxed services follow it
with their own label.

Install the service, srtspec, srt and bun with mise. srtspec takes an alias
like every other component
([Getting started](GETTING-STARTED.md#one-tool-with-mise)), and
[The pattern](#the-pattern) covers srt and the runtime:

```sh
mise tool-alias set srtspec github:mad01/thismoon
mise use -g "srtspec[version_prefix=srtspec/]"
```

Fetch the rendered settings for the service. Take the file from the tag of
the version you installed, so the settings match the binary:

```sh
mkdir -p ~/.config/srt
curl -fsSLo ~/.config/srt/events.json \
  https://raw.githubusercontent.com/mad01/thismoon/events/v1.1.0/recipes/events/events.srt.json
```

The settings deny reads under your home directory and allow `~/code/bin`,
where a fleet install puts the binary. A mise install lives elsewhere, so
add its directory in the
[machine-local layer](#the-machine-local-expansion-layer),
`~/.config/srt/events.local.json`:

```json
{
  "_comment": "events is a mise install on this machine",
  "filesystem": { "allowRead": ["~/.local/share/mise/installs/events"] }
}
```

Register the service with `srtspec run` as the program and mise's `global`
link as the binary. mise keeps that link in the install directory, pointed
at the version `mise use -g` selected:

```sh
t-man add --name events -- "$HOME/.local/share/mise/shims/srtspec" run \
  "$HOME/.config/srt/events.json" \
  "$HOME/.local/share/mise/installs/events/global/events" \
  serve --port 7430 --workdir "$HOME/.local/share/events"
```

The layer lists the whole install directory because a symlink resolves
before the read check: `global` and the version it points at both sit under
that directory. A mise shim doesn't work as the binary inside the
sandbox, so name the real path. After `mise upgrade`, `global` points at
the new version, and `t-man restart events` picks it up.

### flows: each step in its own sandbox

flows runs the commands its owner declares in workflow files. A sandboxed
process cannot give a child more access than it has, so one sandbox
around serve would hold every workflow to the same grants. serve therefore
runs outside srt and starts each run step through `srt-run`, with settings
built from that step's workflow. The decision and its costs are
[docs/adr/0063](adr/0063-flows-sandboxes-each-step-not-itself.md).

- **The registration** is `t-man add --name flows --path <PATH>
  --extra-log sandbox=... -- ~/code/bin/flows serve ...`, with no `srt-run`
  in front. serve refuses to start when `SRT_RUN` is in its environment,
  which is what a registration under `srt-run` gives it.
  `recipes/flows/flows-service-test.sh` checks the line.
- **The launch.** serve looks `srt-run` up on its own PATH when it starts,
  and refuses to start when a sandboxed workflow exists and the launcher is
  missing or not executable. A step runs as `srt-run
  ~/.local/state/flows/sandbox/flows.<workflow>.json /usr/bin/env
  PATH=<serve's PATH> <argv>`. `/usr/bin/env` puts serve's PATH back in
  place of the one `srt-run` builds, which starts with the mise shims dir
  that no step can read. serve drops `SRT_RUN_ALLOW_DOMAINS` and
  `SRT_RUN_LABEL` from a step's environment, so a host comes only from the
  grant.
- **The settings.** serve renders each sandboxed workflow's grant through
  `kit/access`, the renderer `srtspec` uses, and writes the result to
  `~/.local/state/flows/sandbox/flows.<workflow>.json` at every start
  (directory mode 700, files 600). It removes the files no workflow
  declares. The file name is the label, so the ledger and the banners say
  `flows.<workflow>`. No grant may write the state dir, so no step can
  change a policy. `srtspec verify` never sees these files: they come from
  the owner's config at run time, and the config load refuses a grant the
  renderer would refuse. `srtspec explain` reads `~/.config/srt/` only;
  read the file itself instead.
- **The expansion layer** `~/.config/srt/flows.<workflow>.local.json`
  still widens one workflow on one machine, since `srt-run` finds it by
  label. Put the need in the workflow's grant instead: every machine gets
  it, and the load checks it.

What a step reaches:

| Workflow | Reads in `~` | Writes | Network |
|---|---|---|---|
| no `grant` | `~/code/bin` and the config dir | the temp dirs | loopback |
| a `grant` | also `grant.reads` and `grant.writes` | also `grant.writes` | also `grant.hosts` |
| `sandbox = "off"` | all the user can | all the user can | any host |

Outside `~` a sandboxed step reads what the user can. The load refuses
any grant that reaches `~/.ssh` or the home directory as a whole. It also
refuses a write grant that reaches the state dir, the config dir, a
directory on serve's PATH or a step's own command
([`services/flows/config.md`](../services/flows/config.md), "Sandbox and
grant keys").

serve itself has the user's full access: it reads every file the user
can, writes anywhere the user can and may reach any host. No sandbox
contains a bug in serve. What stands in for one:

- serve listens on `127.0.0.1` only.
- serve refuses every request whose Host is not a loopback name with its
  port, and a request from another origin that changes state. So a web
  page cannot drive it.
- The load refuses a grant that would let a step write the config dir,
  the state dir, a directory on serve's PATH or a step's command. So no
  step can change what serve runs or the policy it runs under.

serve does not authenticate calls on loopback. A step of one workflow can
start a run of a wider one with input it picks, send a value to a wait or
cancel a run. A step can also call every other service that listens on
this machine, since its sandbox allows every loopback port. The config
dir is the trust boundary: whoever can write it, or a file it links to,
decides what runs and what it reaches.

### git inside the sandbox

A service that runs git under `denyRead: ["~"]` needs two things:

- **A global config git can skip.** git dies on a read-denied
  `~/.gitconfig` (`fatal: unable to access '~/.gitconfig': Operation not
  permitted`). moondb only runs read-only commands
  (`rev-parse`, `blame`), which need no identity or credential helper, so
  it gets `--env GIT_CONFIG_GLOBAL=/dev/null`. The repo's own `.git/config`
  has to stay readable, because git reads it on every command.
- **A readable developer directory.** `srt-run` puts `/usr/bin` ahead of the
  caller's `PATH`, so git resolves to `/usr/bin/git`, an xcrun shim that
  loads libxcrun from the active developer directory. A Homebrew git earlier
  in t-man's `--path` doesn't change that. An Xcode under `$HOME`, such as a
  beta in `~/Downloads`, is unreadable inside the sandbox, and every git call
  fails with `xcrun: error: invalid active developer path`. The Command Line
  Tools under `/Library` are always readable, so the deps and moondb hooks
  add `--env DEVELOPER_DIR=/Library/Developer/CommandLineTools`
  when that directory exists. Machines without them keep `xcode-select`'s
  choice.

Note: the machine can fix the developer directory for every process instead,
with `sudo xcode-select -s /Library/Developer/CommandLineTools` or by keeping
Xcode under `/Applications`. The hooks don't depend on it.

### Probing on an alternate port

Probe a settings change without touching the live service: no `ralph up`,
no restart, no re-registration. Copy the store to a scratch directory under
`~`, and write a copy of the settings with the workdir swapped for it. Then
run the installed binary on another port, with the environment launchd
gives an agent. Keep the copy named `<label>.json`, so ledger lines carry the
service's label, and keep it outside every `allowWrite`:

```bash
mkdir -p ~/srt-probe ~/.local/state/srt-probe
cp -R ~/.local/share/events ~/.local/state/srt-probe/events
jq '.filesystem[] |= map(if . == "~/.local/share/events"
      then "~/.local/state/srt-probe/events" else . end)' \
  recipes/events/events.srt.json > ~/srt-probe/events.json
cd / && env -i HOME="$HOME" USER="$USER" TMPDIR="$TMPDIR" \
  PATH=/usr/bin:/bin:/usr/sbin:/sbin \
  ~/code/bin/srt-run ~/srt-probe/events.json \
  ~/code/bin/events serve --port 17430 \
  --workdir ~/.local/state/srt-probe/events > /private/tmp/events-probe.log 2>&1 &
```

Hit `/version` and the main read endpoints, exercise one write, then read
the ledger lines for the label:

```bash
grep -F "$(printf '\tevents · ')" ~/.local/share/speak/logs/sandbox-denials.log | tail
```

A scratch directory under `~` exercises the same carve-out as the real
workdir. Send the probe's output outside `~`: srt's launch bash reads the
metadata of its own stdout and stderr, and a log file under `~` turns that
into an alert. The fleet ignore list covers only t-man's own
`~/Library/Logs/<name>/stdout.log` and `stderr.log`. Kill the probe when
done.

## Sandboxing an agent's shell

A coding agent's shell tool runs whatever the model asks, so it is the
process with the least predictable access and the one most worth
confining. The same three pieces apply, with the agent's tool where the
MCP client or t-man would be.
[`examples/dotfiles/recipes/agent-shell/`](../examples/dotfiles/recipes/agent-shell/)
is the template: the manifest, its render, the wrapper the tool spawns, and
the watcher ignore line.

The policy differs from a service's in three ways, all in the manifest:

- **The workspace is `.`.** A service has one workdir; an agent's shell has
  whichever directory the session runs in. srt resolves a relative entry
  against the command's working directory, so `.` in `allowRead` and
  `allowWrite` is the workspace wherever it is, and the relative secret
  globs (`**/.env`, `**/*.pem`) keep that tree's secret files unreadable
  even when it sits outside the code roots. The manifest fields refuse
  relative paths, since a service launched from `/` has no workspace, so
  these go in `extra`. The wrapper keeps the caller's cwd for the same
  reason: no `cd /`. Never make the home directory the workspace: `.` would
  then be `~` and lift the read deny. `denyWrite` names the policy
  directories even so.
- **Code roots and toolchains readable.** `~/code` and `~/.worktrees` for
  the repos, plus mise's installs, shims, state and cache for the tools.
  For builds, `~/go`, the Go build cache and Go's telemetry counters. For
  the commit identity, `~/.gitconfig*` and the includes beside it. Nested
  denies keep `.env` and key files under the roots unreadable. Credentials
  stay out: the keychain, `~/.ssh` and `~/.config/gh` are never allowed, so
  a `git push` fails inside the sandbox and runs outside it, through
  whatever permission step the agent has.
- **Egress per command.** The manifest's only egress is
  `via SRT_RUN_ALLOW_DOMAINS`. The tool sets the variable for a command
  that needs a host (`github.com,*.github.com` for a fetch, a registry for
  an install) and leaves it unset otherwise, so the default command has no
  network. `allowPty` is on, for test runners and pagers that open a
  terminal.

Wiring it into the tool call: spawn
`recipes/agent-shell/agent-shell.sh "<command>"` where the tool would spawn
`bash -c "<command>"`, with the workspace as cwd and the tool's own timeout.
The wrapper rebuilds the environment from an allow-list (`PATH`, `HOME`,
the locale and terminal variables, the Go variables,
`SRT_RUN_ALLOW_DOMAINS`). It sets `DEVELOPER_DIR` to the Command Line Tools
when the machine has them ([git inside the sandbox](#git-inside-the-sandbox)),
then execs `srt-run`, so stdout, stderr and the exit code are the command's.
srt forwards `SIGTERM` and `SIGINT` to the command, so the tool's timeout
works as it does on bash. A denied command fails with
`Operation not permitted` from the kernel or
`CONNECT tunnel failed, response 403` from srt's proxy. A tool with an
unsandboxed retry matches those strings, asks, and runs the command bare.
That step is the agent's, not the sandbox's.

Denials carry the label `agent-shell`. An agent probes paths all day, so
the template ships the machine ignore line `^agent-shell ·`. Every denial
still lands in the ledger as `IGNORED`, and
`sandbox-audit.sh ledger agent-shell` is the record of what the agent
tried. Drop the line to get a banner per denial instead. A machine that
needs one more root for the agent adds it to
`~/.config/srt/agent-shell.local.json`
([the expansion layer](#the-machine-local-expansion-layer)), never to the
manifest.

## Triaging a denial

`sandbox-watch` (a t-man agent, registered by the
[speak recipe](../recipes/speak/CLAUDE.md)) tails the live log for denials.
srt tags every deny rule with the base64 of the command it ran, which holds
the `SRT_RUN=<label>` marker. The watcher decodes it and writes each fleet
denial as `label · process(pid) · operation · target`, e.g.
`present · present(123) · file-read-data · /Users/x/.aws/credentials`:

- Banner. One Notification Center banner per 60s batch of `ALERT`
  lines.
- Ledger. Every fleet denial goes to
  `~/.local/share/speak/logs/sandbox-denials.log`, tagged `ALERT`, or
  `IGNORED` with a reason (`ignore-list`). Denials from an agent's own bash
  sandbox carry srt's tag but no marker; they land there as
  `IGNORED ... foreign` and never notify; one launched through the
  template's wrapper carries the `agent-shell` label instead
  ([Sandboxing an agent's shell](#sandboxing-an-agents-shell)). Each
  banner is mirrored to
  `sandbox-notifications.log` beside it. `t-man logs sandbox` shows both.
- Ledger format. A line is tab-separated
  `time  status  summary  [reason  [×N]]`. Each `ALERT` is written as it
  arrives. `IGNORED` lines are held for the 60s window, or until the next
  `ALERT`, and written once per distinct denial. Repeats with the same
  label, process name, operation, target and reason, under any pid, become
  a trailing `×N` on the first sighting's line, which keeps that
  sighting's time and pid. A process that execs the same helper every few
  seconds then costs a few lines a minute, not one per denial.
- Rotation. The watcher rotates both files itself at a window boundary. A
  file past 5 MiB moves to `.1`, older ones shift up, three generations
  are kept, and the live file starts again empty under the same path.
  `sandbox-audit.sh ledger [label]` reads every generation, oldest first.
  Follow the live file with `tail -F` or `t-man logs -f`, which both
  reopen it by path.
- Events. Each banner is also posted to events.this with source
  `sandbox-watch` and tags `command` (the label), `process`, `op`,
  `unique`, and `status`.

Three outcomes:

1. **Real breakage.** The tool's function fails and the denied path is
   something it legitimately needs. Add the narrowest allow (a path, not a
   parent directory) to its manifest and render, or to the machine's
   expansion layer when only that machine needs it. For a flows step
   (label `flows.<workflow>`), the allow goes in that workflow's `grant`.
   Restart the process and confirm it works. Never add allows preemptively.
2. **Expected noise.** The tool works and the denial is discovery probing:
   dotenv loaders, AWS/GCP SDK credential chains and `~/.netrc` lookups all
   scan paths they never use. Add a tight extended-regex (ERE) line to
   `~/.config/sandbox-watch/ignore.conf` with a comment saying why it's
   benign. Fleet-wide defaults ship in
   [`recipes/speak/sandbox-ignore.conf`](../recipes/speak/sandbox-ignore.conf)
   through a commit to this repo. A pattern can scope to one process with
   `^<label> · `.
3. **Compromise indicator.** An unexpected read of a secrets path (`~/.ssh`,
   keychains) or a network attempt from a process with no allowed domains,
   especially right after a pin bump. Don't allow or silence it. Diff the
   dependency graph against the previous pins and treat it as a potential
   supply-chain compromise until explained.

Never silence or allow a denial you can't explain. A silenced credential
read you didn't expect is exactly what an attacker wants ignored.

### Probing a process by hand

Run the binary under `srt-run` from a shell and watch the ledger:

```bash
tail -F ~/.local/share/speak/logs/sandbox-denials.log &
srt-run ~/.config/srt/present.json ~/code/bin/present mcp
```

`SRT_DEBUG=1` before `srt-run` makes srt print its debug log to stderr: the
command it wrapped, the allowed hosts, and the restrictions it applied.
Probe with a fresh path and a binary that hasn't violated recently. The
kernel reports a denial once per operation and target and folds repeats
into "N duplicate reports". It also throttles a binary that keeps
violating. After one burst from `gcat`, its later denials went unreported
for minutes, new paths included; `/bin/cat` on the same paths was reported
at once. The access is still blocked either way; only the report is
missing.
[`sandbox-audit.sh stream`](../recipes/speak/sandbox-audit.sh) shows every
denial on the machine, the system's own included, with the decoded label
under each srt-tagged line. After every pin bump, run the real workload
with one of these open and explain anything new.

## Limits

- Live telemetry is lossy. Denials only stream reliably live, with the
  predicate `eventMessage CONTAINS "deny(1)"` at default level;
  `--level debug` drops them. The kernel reports each operation and target
  once, folds repeats, throttles a binary that keeps violating, and
  `log show` after the fact is unreliable. Enforcement is solid;
  observability isn't a complete audit trail.
- srt records nothing itself. The CLI prints no violations (upstream
  issue #582), so `sandbox-watch` is the only tap.
- Apple Events are off unless the settings set `allowAppleEvents`.
- One srt parent per process. srt stays running beside each sandboxed
  process to run its proxies, so every MCP server costs one extra bun
  process, or node without bun ([bun or node](#bun-or-node)).
- Launch noise. srt starts commands through bash, and its base profile
  denies `sysctl-read kern.iossupportversion` for each process in the exec
  chain. The fleet ignore list silences it.
- Resolver noise. A Go binary resolves the proxy's `localhost` through
  libSystem first. Each API call therefore logs a denied connect to
  mDNSResponder, a denied UDP query, and a denied bind before the lookup
  succeeds from `/etc/hosts`. The fleet ignore list silences those three
  shapes; a TCP connect to a real host still shows its target and still
  alerts.

## Gotchas

- `TMPDIR` needs a home. srt sets the child's `TMPDIR` from
  `CLAUDE_CODE_TMPDIR`, else `/tmp/claude`, which it allows but never
  creates, so Go's `os.CreateTemp` fails with "no such file or directory".
  `srt-run` sets `CLAUDE_CODE_TMPDIR` to the caller's `TMPDIR` (else
  `/private/tmp`) and creates it. srt does not add that dir to the write
  allow-list, so a process that writes temp files lists `/private/tmp` and
  `/private/var/folders` in `allowWrite`.
- Symlinks resolve before the check. Seatbelt matches the resolved path, so
  a ralph-managed symlink under an `allowRead` path (a config file linked
  from a repo checkout or from `~/.config/ralph/sources/thismoon`) reads
  only if its target is allowed too. Name the target in `allowRead`: in the
  manifest when every machine links the same target, and in the
  machine-local expansion layer when the target is machine-specific. The
  same holds for `allowWrite`.
- Keep the launch machinery outside every `allowWrite`: srt's install,
  bun's install, the mise shims, `srt-run` and `srtspec`, and the settings.
  Under `SRT_DEBUG`, srt warns when its own install sits in a writable path.
