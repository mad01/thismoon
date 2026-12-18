# events

A Go CLI, web service, and MCP server keeping a local event/audit log at
`http://events.this/` (port 7430). Tools emit tagged events (scan summaries,
blocked commits, sandbox denials); events records them in an append-only
per-source log and serves a filterable timeline. events is a log: it pushes
nothing, tracks no reader and takes no acknowledgement; readers follow it
with their own cursor. It never fires notifications.

## How it works

One background process, `events serve`, owns the per-source JSONL store and
runs the web page and JSON API. The `events` CLI and the MCP tools are thin
HTTP clients to it. Nothing else touches the files, so serve must be running
for anything else to work, and there's no lock contention.

Producers reach it three ways: `events emit` on the CLI, the `events_emit` MCP
tool, or a direct `POST /api/events` (what other tools in this repo use, since
they can't import this module's internal packages). The timeline itself
renders client-side: the page fetches `/api/events` in pages as you scroll
and live-tails every 7s for new activity.

A workflow that acts on what happened follows `GET /api/feed` instead. It
returns the events that carry a kind, oldest first after a cursor the reader
keeps. A `gap` flag says that one left the store before the reader got to
it. Delivery is at least once, so a reader handles a repeat.

## Install

```bash
make install   # builds and installs ~/code/bin/events (adhoc codesigned on macOS)
```

Or via ralph; it ships from the thismoon monorepo:

```bash
ralph up   # builds events and registers the t-man agent
```

## Usage

`events serve` runs as a launchd user agent via t-man:

```bash
events serve --port 7430
```

```bash
t-man status events      # check the agent
t-man restart events     # restart after a binary rebuild
t-man logs events        # stdout logs
```

| Flag | Default | Description |
|------|---------|-------------|
| `--port` | `7430` | Listen port |
| `--workdir` | `~/.local/share/events` | Store location |
| `--base-url` | `$EVENTS_BASE_URL` | Serve URL the CLI/MCP clients talk to |
| `--per-source-cap` | `500` | Newest events kept per source (serve only) |
| `--global-cap` | `1500` | Max events one query or feed page returns (serve only) |
| `--kind-keep` | `168h` | How long an event with a kind stays past the per-source cap (serve only) |
| `--kind-cap` | `20000` | Max events with a kind kept per source (serve only) |

Emit and query events:

```bash
events emit --source deps --title "3 advisories" --level warn \
  --tag repo=catalog --message "OSV flagged 3 packages"

events emit --source demo --title "build 42 done" --kind demo.done --key build.42

events list --source deps --level warn --limit 20
events list --kind demo.done          # exact match on the kind
events list --since 24h               # a window: 90m, 24h, 7d, or an RFC 3339 time
events list --after-id <id>           # only events newer than an id, for polling
events purge --source deps            # drop a whole source
events purge --source deps --before <id>   # or only events at/before a cursor
```

Levels are `info` (default), `warn`, and `error`. A `--kind` says what
happened, a name readers match on: 1 to 64 of `a-z`, `0-9`, `.`, `_`, `-`,
starting with a letter or digit. A `--key` (1 to 128 of the same) names one
event: a second emit with the same source and key, while the first is
still held, records nothing. It prints the first event's id, notes `already
held` on stderr and exits 0. Events
with no key are never deduplicated. Other processes emit by POSTing JSON to
`http://events.this/api/events`, at most 512 KiB of it. Purge is deliberately
CLI + API only; deletion stays human-triggered.

## Kinds the producers send

The producers in this repo set a kind on the events a workflow could start
from. Each kind is `<source>.<what>`, so a reader can match one kind or a
whole source (`status.*` in a flows `on` list). Only flows sets a key, the
run id, because it tries a failed post again. No other producer posts the
same occurrence twice, and a wrong key would drop a real event. A belt-ledger
session end carries no key, since a resumed session ends again under the
same session id; a consumer that wants one run per session keys its own
events by the `session_id` tag. The
[session recap example](../flows/examples/session-recap/README.md) in
flows does that.

| Source | Kind | When it fires | Key |
|--------|------|---------------|-----|
| `belt` | `belt.override.set` | `belt override set` turns a guard override on | none |
| `belt` | `belt.override.extended` | `belt override extend` pushes an override's expiry | none |
| `belt` | `belt.guard.denied` | a guard denied a tool call, at `warn` | none |
| `belt` | `belt.guard.advised` | a guard in hint mode let a call through with advice, at `info` | none |
| `belt` | `belt.guard.warned` | a guard let through a call it would have denied, in soft mode or under a commit-guard override, at `warn` | none |
| `belt` | `belt.hint.fired` | a hint added advice to a tool call or to a session or subagent start, at `info`. `agent-memory` and a custom hint set to `skip_event` post nothing | none |
| `belt-ledger` | `belt-ledger.<event>` | `belt record <event>`, for each of its ten lifecycle events (`subagent-start`, `subagent-stop`, `task-completed`, `teammate-idle`, `permission-denied`, `notification`, `pre-compact`, `post-compact`, `session-end`, `stop-failure`) | none |
| `belt-ledger` | `belt-ledger.headless-end` | `belt record session-end` for a headless run, one whose `CLAUDE_CODE_ENTRYPOINT` is set and is not `cli`. A headless run (`claude -p`, the SDK) ends under this kind, never under `belt-ledger.session-end`; its `event` tag stays `session-end` | none |
| `csl` | `csl.sync.completed` | a sync run that pulled, indexed, pruned, or had a pull fail | none |
| `csl` | `csl.repo.reindexed` | the `csl_repo_reindex` MCP tool reindexed a repo | none |
| `d-man` | `d-man.routes.reloaded` | a routes change was applied | none |
| `d-man` | `d-man.routes.reload-failed` | a routes reload failed; the old routes stay | none |
| `deps` | `deps.scan.completed` | a full check finished, `warn` when it flagged or missed anything | none |
| `deps` | `deps.advisories.new` | the banner for newly flagged advisories went out | none |
| `deps` | `deps.advisories.malicious` | the banner for newly flagged malicious packages went out | none |
| `deps` | `deps.advisories.acknowledged` | advisories were marked resolved | none |
| `flows` | the workflow's `emit` | a run of a workflow with `emit` set completed | the run id |
| `present` | `present.page.created` | a page was created, by the MCP tool or a markdown import | none |
| `present` | `present.page.updated` | a page was updated through the MCP tool | none |
| `present` | `present.section.patched` | one section of a page was patched | none |
| `present` | `present.page.deleted` | a page was deleted | none |
| `present` | `present.page.shared` | a page was pushed to the shared instance, or the shared instance took one | none |
| `present` | `present.shared.replaced` | the shared instance replaced a page from a new push | none |
| `present` | `present.deck.command` | a deck command (start, stop, next, prev, goto) was sent to a page's deck | none |
| `sandbox-watch` | `sandbox-watch.denied` | a window's batch of fleet sandbox denials raised a banner | none |
| `speak` | `speak.tts.failed` | a synthesis failed; the `kind` tag holds the failure class | none |
| `status` | `status.service.down` | a service went from up to down | none |
| `status` | `status.service.recovered` | a service went from down to up | none |
| `status` | `status.service.crash-looping` | a service crossed the restart threshold | none |
| `status` | `status.service.stale-binary` | a service started running an older build than the one installed | none |
| `status` | `status.service.binary-current` | a service runs the installed build again | none |
| `suspenders` | `suspenders.commit-blocked.guard` | the pre-commit guard blocked a commit for internal names | none |
| `suspenders` | `suspenders.commit-blocked.scan` | the secret scan blocked a commit | none |
| `t-man` | `t-man.service.created`, `.updated`, `.removed` | a reconcile created, updated or removed a service | none |
| `t-man` | `t-man.service.create-failed`, `.update-failed`, `.delete-failed` | that reconcile action failed | none |

belt and the ledger post their own errors with no kind, on purpose: an
unreadable payload or config, a custom guard or hint whose command fails, a
recovered panic, and the ledger's `belt record failed` entry. Each reports
a fault in belt or its setup, which fires on every hook call until someone
fixes it. With a kind, each would be held for a week, up to the 20,000
events with a kind a source keeps, instead of falling out past the newest
plain events. A `belt-ledger` entry keeps the `belt-ledger.` prefix when
`ledger.source` names another source.

## Endpoints

| Path | Description |
|------|-------------|
| `GET /` | Client-rendered timeline (filters, day separators, burst coalescing, infinite scroll, ~7s live tail) |
| `GET /api/events` | JSON array, newest first (`?source=&level=&kind=&q=&since=&after_id=&before=&limit=`); `since` is a time window such as `24h` or `7d`, `after_id` and `before` are event-id cursors |
| `GET /api/feed` | Events with a kind, oldest first after a cursor (`?after=&limit=&wait=`); returns `{"events":[…],"cursor":"…","gap":false}`. `after=head` starts at the newest event, `wait` (up to `60s`) holds an empty read until the next one |
| `POST /api/events` | Emit one event, with `Content-Type: application/json` (415 otherwise); returns `{"id":"…"}` (201), or the held event's id with `"duplicate":true` (200) on a repeat of its source and key; 413 for a body over 512 KiB |
| `DELETE /api/events?source=<s>[&before=<id>]` | Purge a source; returns `{"purged":n}` |
| `GET /api/sources` | Sources with counts |
| `GET /healthz` | 200 |
| `GET /version` | Build metadata: `version`, `commit`, `tag`, `build_time` |
| `GET /webkit/` | Shared chrome from the in-module `webkit` package |

serve authenticates no request, so it refuses the ones a web page could
send. On every route, a `Host` other than `localhost`, `127.0.0.1` or
`[::1]` with serve's port is a 403: a page on a name rebound to `127.0.0.1`
can't read the log. A POST or DELETE from another origin is a 403 too
(Go's cross-origin protection), so a page can't forge or purge events. The
CLI, the MCP server, curl and the timeline page, also through d-man as
`http://events.this/`, pass.

## MCP

Ask in plain language: "what's happened with deps today", "any errors in the
last hour", "log that the release finished". Claude calls the `events_*` MCP
tools:

- `events_query`: query the log, newest-first; filter by source, level, kind, text, a `since` window (`24h`, `7d`), or an `after_id` cursor; the primary tool for debugging what happened
- `events_sources`: list sources with their event counts
- `events_emit`: record a single event (`source` and `title` required, `kind` and `key` optional); on a repeat of a source and key it returns the held event's id with `duplicate` true
- `events_doctor`: run the `events doctor` checks and return the report

Purge has no MCP tool; deletion stays CLI + API only, human-triggered.

On a standalone install, register the server once: `claude mcp add --scope user events -- events mcp`. On a ralph-managed machine, skip the manual command: registration ships from the consuming repo's companion recipe (`docs/adr/0006` at the repo root) via its agent-sync `servers.json` instead (worked example: `examples/dotfiles/recipes/agent-config/`). Either way, `events serve` must already be running: the CLI and MCP tools are thin HTTP clients to it and return an unreachable error otherwise (see How it works). There's no brew formula for events yet, so start it directly (`events serve`) or under a process supervisor. Confirm with `claude mcp list`, then `events doctor` if a tool call fails.

## Where things live

- Events: one JSONL file per source under `~/.local/share/events/sources/<source>.jsonl`, oldest first
- Binary: `~/code/bin/events`
- Web + API: `http://events.this/` (or `http://localhost:7430/`)

Each source keeps its newest 500 events in memory (`--per-source-cap`); the
ralph recipe runs serve with 2,500. An older event with a kind also stays
for a week (`--kind-keep`), up to 20,000 per source (`--kind-cap`). Once a source file grows past 1.5× the events
the source holds in lines, it's compacted in place (temp file + rename). Event IDs are time-sortable, so lexical order is time order;
the ID doubles as the `after_id` cursor for polling. Removing the service doesn't
delete the JSONL files.

## Develop

```bash
make test           # go test ./...  (hermetic: t.TempDir + injected clock)
make build          # ./events
```

A test in another component that needs a real events server calls
`eventstest.Start(t)` (package `services/events/eventstest`): it serves the
real handler over a store in `t.TempDir()` and returns the base URL.

See [`CLAUDE.md`](CLAUDE.md) for the architecture: the store, the HTTP API, and
the MCP tools.

## Docs

- [architecture](architecture.md): internal structure and data flow
- [operating](operating.md): runtime behavior, failure modes, first moves
- [why](why.md): why this component exists
- [config](config.md): configuration reference
