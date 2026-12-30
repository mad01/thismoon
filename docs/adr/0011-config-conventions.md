# ADR-0011: one configuration surface across components

**Date:** 2026-08-29
**Status:** Accepted, amended 2026-12-06, 2026-12-18, 2026-12-19 and 2026-12-30

**Scope:** every component under `services/` and `tools/`, plus the shared
`confdir`, `envdefault`, `httpserve`, and `notify` packages, now in
moon-kit. Decided after an inventory of every flag, environment variable,
and config file in the repo, reviewed against current CLI and MCP practice.

**Amended 2026-12-19:** d-man left this repo for its own,
[mad01/d-man](https://github.com/mad01/d-man). The d-man parts below (its
settings `PATCH` and site list, the root daemon's files, and the root
daemon's writes and block page in the 2026-12-18 amendment) describe code
that now lives there. The record lives on there too, as d-man ADR-0011.

**Amended 2026-12-30:** the shared packages moved to
[mad01/moon-kit](https://github.com/mad01/moon-kit), and the additive-only
rule for their exported signatures moved with them: moon-kit's `CLAUDE.md`
holds it now. The conventions below still bind every component here.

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
cobra resolves the whole chain in one pass, and `moon-kit/envdefault` is that
read. A value that is set but unparseable warns once on stderr and falls
back. A typo in a port number is worth a word, and not worth refusing to
start over.

**Config location.** Every component with a config file accepts both
`--config` and `<NAME>_CONFIG` to relocate it. Paths resolve through
`moon-kit/confdir`, which honors `XDG_CONFIG_HOME` when it holds an absolute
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
component goes through moon-kit: directory resolution and tilde expansion in
`moon-kit/confdir`, environment defaults in `moon-kit/envdefault`, the events
archive client in `moon-kit/notify`. Parse-failure semantics stay per component, for the
reason above.

## Consequences

- Migration is per component and lands piecemeal. The rules bind new code
  and touched code first; a component nobody is editing keeps working. The
  inventory this ADR came from is the checklist.
- The shared packages gain three and are a cross-repo compatibility surface,
  so their exported signatures are additive-only. moon-kit keeps that rule
  now, for this repo and every other importer.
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

When the legacy path may be dropped was not recorded.

**The root daemon's files.** d-man's daemon runs as root under launchd. A
leading `~` there means root's home (`/var/root`), not the user's, and no
routes live there. The daemon is registered with a `--config` that names the
user's routes file, so that file's directory is the one user path it holds.
d-man keeps three rules for it:

- serve keeps its UI settings file, `ui-settings.json`, beside the routes
  file unless `--settings-file` moves it. serve writes this file, but it
  does not go under `XDG_STATE_HOME` as the Directory kinds rule asks.
- `d-man profile` runs as the user. It rewrites a leading `~/` in
  `games_dir` to that user's home before it writes the routes file the
  daemon reads.
- With no `--config` and no `DMAN_CONFIG`, the per-user routes file
  resolves under root's home and is not there. Then `/etc/d-man/routes.toml`
  is used when it exists. A daemon whose plist passes no `--config`, such as
  the one brew services writes, needs this.

The fallback came in on 2026-07-15, the `games_dir` rewrite on 2026-10-21
and the settings file on 2026-11-13.

**A service that starts on a broken config.** The Parse failure rule names
two postures for a service: degrade to defaults and say so on stderr, or a
hard startup error. speak takes a third, which its `config.md` describes. A
config file that cannot be parsed, has an unknown field or selects a
provider with no block, and an active block that cannot be used, yield a
provider that fails every synthesis with the reason as a `config` error.
serve and mcp start anyway and log the reason to stderr. The landing page,
the speech endpoint, the MCP tools and doctor all show it, and speak never
falls back to another provider quietly. speak has done this since
2026-09-23.

**API keys come from the environment only.** The Precedence rule puts a
flag first. An API key is the exception: no flag takes one, and no config
file holds one. The Go code that reads a key follows this:

- humanizer's `rewrite` reads its key from `WATERMARKS_REWRITE_API_KEY`
  and has no `--api-key` flag, because a key on the command line leaks
  through `ps` and shell history. It took the rule from the Python tool it
  was ported from, on 2026-08-14.
- `moon-kit/llm` reads `LITELLM_API_KEY` and `OPENROUTER_API_KEY` from the
  environment, and csl's config file has no key for them.
- A speak config block names the variable that holds its key
  (`api_key_env`), and speak reads the key from there. speak rejects
  unknown fields, so a key pasted into the file as `api_key` fails loudly.

For every part of this amendment, the alternatives were not recorded.

## Amendment (2026-12-18)

**One guard for the loopback API services.** flows, csl web and events
serve JSON that a page could read, and routes it could drive. They use
the `Host` as an allowlist, which is not trusting it. Before any route, a
`Host` other than `localhost`, `127.0.0.1` or `[::1]` with the port the
request came in on is a 403. So a page on a rebound name reaches nothing.
d-man's proxy sends the backend's address as the `Host`, so their `.this`
names keep working. Then Go's cross-origin protection refuses a request
from another origin that changes state. The check is `LocalOnly` in
`moon-kit/httpserve`. A route that reads a body requires a JSON content type:
every flows body, and events' `POST /api/events`. csl web's one write,
`POST /api/refresh`, has no body, and events' `DELETE` has none either.

**The root daemon writes into the user's directory through a handle.** The
routes file's directory, where serve keeps the settings file and the CA, is
the user's, so the user can swap any name in it between two of root's
steps. A swap between closing a temp file and setting its mode by name
pointed a root `chmod` at any file the user chose. So serve writes there
only through a handle on the directory: a new file is created with
`O_EXCL`, gets its mode on the open descriptor and is renamed within the
directory, never through `os.Chmod`, `os.WriteFile` or `os.MkdirAll` by
name. The CA directory may not be a symlink out of its parent, and a CA
file that is not a regular file is an error. serve reads the settings file
through the same handle, and only when it is a regular file with one link,
owned by root or by the folder's owner: a hard link the user made to a file
only root may read is not read. The files stay where the root daemon's
files rule puts them.

**The block page serves the user's own games only.** serve reads
`games_dir` as root and hands each game to any loopback client that asks
on a blocked host. The user picks `games_dir` in the routes file. So an
open by path would let the user read any file root can, through a link in
the folder or by naming a root-only folder. serve lists and reads the
folder only through a handle on it. It serves or lists an entry only when
the entry is a regular file (a symlink is not) with no second hard link,
and the user who owns the folder owns the file too. Unlike the settings
file, a game root owns is never served, and a folder root owns serves
nothing.

`games_dir` may lead through links. The folder judged is the one the
handle is open on, so a link to a root-only folder exposes nothing and a
link to the user's own folder works. The rule trusts the folder's owner,
so it does not stop a `games_dir` that names a folder of another user who
is not root.

**Root creates only where the folder's owner controls the way to it.** The
user can also point the whole directory, or a parent of it, at a folder only
root may write, before serve opens it. Who controls a folder or link on the
path is whoever can change the folder that holds it: that folder's owner,
plus anyone its group or other write bits let in. The entry's own owner
counts for nothing, since a user can hard-link a link root owns into their
own folder. So, running as root, d-man creates a file or folder in a
directory only when no folder on the path, nor the directory itself, lets
others change what it holds (a sticky folder lets them change only their
own folders). Then it creates one only when the directory's owner is the
one user who controls the path to it, when only root controls the path, or
when the directory is root's own and no user can change a link on the way.
A pointed path then gains the user nothing they could not do alone. The
check walks the path through folder handles from `/`, reading each name in
the folder it holds open. Its verdict counts only for the folder serve's own
handle is open on, so a link swapped during the check cannot split the
folder judged from the folder written. A CA
that is all there loads wherever it is, so the check never stops a working
setup from starting.

Two alternatives were weighed for the second rule. A short-lived child
running as the folder's owner would make that user own the CA key. A
check against the routes file's owner would refuse a root-owned `--ca-dir`
and a `ca install` run before the routes file exists.
