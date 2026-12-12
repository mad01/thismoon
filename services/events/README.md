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

## Endpoints

| Path | Description |
|------|-------------|
| `GET /` | Client-rendered timeline (filters, day separators, burst coalescing, infinite scroll, ~7s live tail) |
| `GET /api/events` | JSON array, newest first (`?source=&level=&kind=&q=&since=&after_id=&before=&limit=`); `since` is a time window such as `24h` or `7d`, `after_id` and `before` are event-id cursors |
| `GET /api/feed` | Events with a kind, oldest first after a cursor (`?after=&limit=&wait=`); returns `{"events":[…],"cursor":"…","gap":false}`. `after=head` starts at the newest event, `wait` (up to `60s`) holds an empty read until the next one |
| `POST /api/events` | Emit one event; returns `{"id":"…"}` (201), or the held event's id with `"duplicate":true` (200) on a repeat of its source and key; 413 for a body over 512 KiB |
| `DELETE /api/events?source=<s>[&before=<id>]` | Purge a source; returns `{"purged":n}` |
| `GET /api/sources` | Sources with counts |
| `GET /healthz` | 200 |
| `GET /version` | Build metadata: `version`, `commit`, `tag`, `build_time` |
| `GET /webkit/` | Shared chrome from the in-module `webkit` package |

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

Each source keeps its newest 500 events in memory (`--per-source-cap`). An
older event with a kind also stays for a week (`--kind-keep`), up to 20,000
per source (`--kind-cap`). Once a source file grows past 1.5× the events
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
