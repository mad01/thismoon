# ADR-0011: one configuration surface across components

**Date:** 2026-08-29
**Status:** Accepted, amended 2026-12-06

**Scope:** every component under `services/` and `tools/`, plus the shared
`kit/confdir`, `kit/envdefault`, and `kit/notify` packages. Decided after an
inventory of every flag, environment variable, and config file in the repo,
reviewed against current CLI and MCP practice.

## Context

Twenty components grew their configuration independently, and the inventory
found the drift that predicts. One service's port is a bare literal in a
flag default while the rest read a `facts.go` constant. One component honors
`XDG_CONFIG_HOME` and one honors `XDG_CACHE_HOME` while eighteen hardcode
`~/.config`. A config file is relocatable by flag in three components, by
environment variable in two, and not at all in two more.
`expandTilde` exists in thirteen copies across two implementations, and two
of them fall back to a cwd-relative path when the home directory cannot be
resolved. That is how a tool running under a stripped environment wrote a
`.config/` tree into whatever directory it happened to start in. That is
also how another read a config from `/.config/...` with a working directory
of `/`.

None of this was decided. Each choice made sense where it landed, and
nothing wrote down the rule the next component should follow, so every new
component picked from the spread it found. This ADR is the missing rule.

Not every difference is drift. The parse-failure posture in particular is
deliberate and stays. A guard tool that shrugs off a broken config stops
guarding, while a service that refuses to start on one takes down a timeline
nobody was looking at.

## Decision

**Ports.** A service port comes from the 7423+ block and is declared as a
constant in the component's `facts.go`, never as a bare literal in a flag
default. The operating doc, the help text, and the running binary then
cannot disagree about which port the service uses.

**Precedence.** Flag, then environment variable, then config file, then
compiled default. The environment read happens inside the flag's default so
cobra resolves the whole chain in one pass, and `kit/envdefault` is that
read. A value that is set but unparseable warns once on stderr and falls
back. A typo in a port number is worth a word, and not worth refusing to
start over.

**Config location.** Every component with a config file accepts both
`--config` and `<NAME>_CONFIG` to relocate it. Paths resolve through
`kit/confdir`, which honors `XDG_CONFIG_HOME` when it holds an absolute
path and uses `~/.config/<component>` otherwise. A home directory that
cannot be resolved is an error. A relative path is never a fallback.

**Directory kinds.** Config, cache, and state are separate. Nothing but
configuration belongs under `~/.config/<tool>`. State honors
`XDG_STATE_HOME` and falls back to `~/.local/state/<component>`.
`confdir.StateDir` takes a legacy directory plus a probe (an artifact only
the component itself writes) and prefers the legacy directory when that
probe is present. csl keeps its index and present keeps its page store where
they already are, while a fresh install lands in the right place. The probe
is not optional detail: provisioning creates these directories on every
machine (a config symlink under `~/.config/<tool>`, an engine virtualenv
under `~/.local/share/<tool>`). So a bare directory test reads as "state
lives here" on machines that have none and pins the whole fleet to the
legacy path forever.

**Parse failure.** The posture is a per-component choice about what the
component is for, made once and written down in its `config.md`. Guard
tools (belt, suspenders) fail closed and loudly on a config that is present
but invalid. Services may degrade to defaults, and then must say so on
stderr. A hard startup error, which is what prs does, is equally correct.
Succeeding quietly on a config nobody can parse is the one outcome ruled
out.

**Defaults are constants.** Every user-facing default is a `facts.go`
constant. The pattern only pays when it leaks nowhere.

**Binding.** HTTP services bind loopback explicitly. Where a service needs
CORS, the allowed origins are an allowlist of loopback and `*.this`
origins, never `*`.

**MCP.** Instructions are always generated from `agentdoc.Facts`. Every
server exposes a read-only `<name>_doctor` tool, because a client with no
shell can call a tool but cannot run `<bin> doctor`. That was the only
recovery path the instructions used to name. Every `mcp` command's help
prints `agentdoc.RegistrationSnippet`. `--base-url` is display-only: it
decorates the links tools return and does not route traffic, and its help
text has to say so, since the name reads like a client setting.

**Sharing.** Mechanical config code that would otherwise be copied per
component goes through `kit`: directory resolution and tilde expansion in
`kit/confdir`, environment defaults in `kit/envdefault`, the events archive
client in `kit/notify`. Parse-failure semantics stay per component, for the
reason above.

## Consequences

- Migration is per component and lands piecemeal. The rules bind new code
  and touched code first; a component nobody is editing keeps working. The
  inventory this ADR came from is the checklist.
- `kit` gains three packages and is a cross-repo compatibility surface, so
  their exported signatures are additive-only from here.
- Honoring XDG moves where a fresh install puts state. The legacy directory
  and its probe are what keep that from being a data-loss event. They are
  load-bearing for csl and present specifically, whose state has lived under
  `~/.config` since before the convention existed. Choosing the probe
  is a judgement per component: it has to be something the component writes
  and provisioning does not.
- Two components send `Access-Control-Allow-Origin: *` today: speak's TTS
  proxy and d-man's proxy. They are the known deviations from the binding
  rule, not exceptions to it, and the allowlist is small (loopback plus the
  `.this` suffix d-man already knows).
- Every MCP server spends one more tool on `<name>_doctor`. Tool budget is
  real, and a client that cannot shell out otherwise has no way to ask why
  a call failed.
- The config file format split stays undecided. YAML and TOML both appear
  here for historical reasons and neither is worth a migration; a new
  config file should match its neighbours rather than start a third
  convention.

## Amendment (2026-12-06)

Recorded from the code on 2026-12-06; the rule is older.

**Cross-site requests.** Binding loopback keeps other machines out. It does
not keep out a page open in the user's browser, which can send requests to
loopback, and these services authenticate no request. So a local HTTP
service refuses a request that a page not on this machine could have made.
The rule, as present, speak and d-man follow it:

- When the browser sends an `Origin`, present's local writes and every
  speak route accept it only if it is http or https on `localhost`, a
  loopback address, or a `.this` host. present's terminal socket checks the
  `Origin` as ADR-0025 records. d-man takes a PATCH to its settings
  document only with an `Origin` equal to the request's own scheme and
  host.
- A browser sends no `Origin` on media, image and frame loads or on links.
  There `Sec-Fetch-Site: cross-site` gives the page away: speak refuses
  such a request unless it is a top-level navigation to its own page, and
  present's local writes refuse every request so marked.
- A request with neither header (curl, a CLI, a doctor check) passes. The
  PATCH to d-man's settings document is the exception: it needs an
  `Origin`.
- Leaving out CORS headers is not enough. A browser still sends a simple
  request (a form post, a text/plain fetch, an `<audio src>`) and only
  hides the answer. The route may act before it answers: speak spends
  synthesis, present writes a page. present's local writes also require a
  JSON content type, which no form can send cross-origin without a
  preflight.
- The `Host` is never trusted on its own. A DNS name an attacker controls
  can resolve to 127.0.0.1 (DNS rebinding), and an `Origin` on that name
  then matches the `Host`. So present and speak never consult the `Host`,
  and present's terminal socket runs its own check before the WebSocket
  library's, which trusts an `Origin` equal to the `Host`. d-man compares
  the two for its settings PATCH only after the `Host` has matched a
  configured route: a rebound name gets a 502 before any path d-man
  answers itself.

The alternatives were not recorded.

**The CORS deviations are gone.** The Consequences say speak's TTS proxy
and d-man's proxy send `Access-Control-Allow-Origin: *`. Neither does now:
both moved to an allowlist on 2026-08-29, the day this record was written.
speak reflects an allowed `Origin` back with `Vary: Origin` and sends no
CORS header to any other origin. d-man does the same on its site list only,
and its settings document sends no `Access-Control-*` header at all. `*` let
any page the user was browsing read from them: speak's speech endpoint, and
d-man's list of this machine's local services.

**Legacy state directories.** The Directory kinds rule prefers a legacy
directory while its probe is present. The code adds one rule to it: the
binary keeps using that directory and moves nothing out of it. speak keeps
`~/.local/share/speak` while it holds `audio/`, so an upgrade does not
strand its playback lock and audio cache. present keeps `~/.config/present`
while it holds `pages/`. Pages are not migrated, so a machine that has them
must not be pointed somewhere else. Each of these tools therefore has two
possible state locations. Their docs name both, and doctor checks the one
the binary resolved.

When the legacy path may be dropped was not recorded. The alternatives were
not recorded.
