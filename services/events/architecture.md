# events architecture

## Overview

events is the local event log service: producers record what happened on the
machine and humans and agents read one filterable timeline. At runtime
`events serve --port 7430` (loopback only, fronted by d-man as
`http://events.this/`, run as a t-man agent) is the single writer. It owns the
per-source store and serves the timeline, the JSON API, and `/webkit/`. The
`events` CLI and `events mcp` hold no state; both are thin HTTP clients to the
serve API. events is a log: it pushes nothing, tracks no reader and takes no
acknowledgement; readers follow it with their own cursor (docs/adr/0061). It
never fires a notification and has no ticker.

## Structure

```
cmd/events/          entrypoint, delegates to internal/cli
internal/
  cli/               Cobra commands: serve, emit, list, purge, mcp, version
  event/             Event model: validation, source sanitization,
                     time-sortable ID minting (no I/O)
  store/             per-source in-memory ring buffers + JSONL persistence
  server/            HTTP API + webkit web page (embedded index.html)
  client/            HTTP client used by the CLI and mcpserver
  mcpserver/         MCP stdio tools, thin client over the API
eventstest/          Start: the real handler over a temp store, for the
                     tests of other components
```

`internal/server` mounts the shared chrome with `webkit.Mount(mux)`. The
timeline is client-rendered and paged: `index.html` fetches `/api/events` in
200-event pages and loads older pages with `?before=<oldestLoadedId>` as a
sentinel at the bottom scrolls into view. It live-tails with
`?after_id=<newestId>` every 7 seconds (docs/adr/0005; events was client-side
before that convention landed). Active filters are passed to the API so
matches older than the loaded window still surface.

## Data flow

The emit path has three entrances that converge on one handler: `events emit`
(CLI), the `events_emit` MCP tool, and a direct `POST /api/events`. That is
how sibling components in this repo emit since they cannot import each other's
internal Go packages. The server reads at most 512 KiB of body; a larger one
is a 413. It validates the payload through `internal/event`: source and
title required, source sanitized, level one of info/warn/error, kind and key
in their patterns.

When the source already holds the event's key, the store returns the held
event and the handler answers 200 with `duplicate: true`. Otherwise the
store stamps `Time` in UTC as `max(now, last + 1ns)`, so ids
always rise, and mints a time-sortable ID (zero-padded unix nanos plus two
random bytes) so lexical order is time order. It appends one line to the
source's JSONL file, then adds the event to the source's mutex-guarded slice
and cuts that slice to what retention keeps. A stored event with a kind
wakes the held feed reads.

Reads run the same path in reverse: `GET /api/events` filters by source,
level, kind, substring, a `since` time window, and `after_id`/`before`
cursors and returns newest first. `events_query` and `events list` call it over HTTP.
`since` takes the fleet's shared span grammar (`moon-kit/timespan`, the one moondb
and worklog use), so `24h` means the same on every tool. Both cursors are
event IDs, which makes polling for new activity (`after_id`, exclusive lower
bound) and paging back through history (`before`, exclusive upper bound) a
lexical comparison. A `since` that is itself an event id is read as
`after_id`, the meaning `since` had before `after_id` existed, so older
pollers keep working. Purge is the one subtractive path: `DELETE /api/events?source=`
drops a whole source or only events at or before a cursor. It is deliberately
reachable from the CLI and HTTP API only, never as an MCP tool.

A reader that follows the stream calls `GET /api/feed` instead: the events
with a kind above its cursor, oldest first across all sources, with the
cursor to pass next and a `gap` flag. The reader keeps the cursor; serve
keeps none. With `wait`, a read that finds nothing holds until a stored event
with a kind wakes it or the wait ends. Requests take serve's signal context
as their base, so a held read also ends when serve shuts down. `gap` compares the cursor with the
lost mark, the newest id of an event with a kind that left the store.

## Storage

The store lives under `~/.local/share/events/` (overridable with
`EVENTS_WORKDIR`) as one JSONL file per source:
`sources/<source>.jsonl`, one JSON event per line, oldest first. Each source
keeps its newest 500 events in memory (`--per-source-cap`; the ralph recipe
sets 2,500). An older event with a kind also stays until it is 168 hours
old, up to 20,000 events with a kind per source. So with the defaults a
source holds at most 20,500. The cut runs at each append and at load. An
event with a kind that it drops raises the lost mark, which serve saves to
`feed-lost.json` before a rewrite or a purge erases the event's line.

An append is an O(1) line write. When a file outgrows 1.5x the events its
source holds (at least the cap) it is compacted, rewritten atomically (temp
file, then rename) from memory. A global cap (default 1500) bounds how many
events one query or feed page returns across sources. The files are plain
JSONL and outlive the service if it is removed.

## Interfaces

HTTP: `GET /` (timeline), `GET /api/events` with `source`/`level`/`kind`/`q`/
`since`/`after_id`/`before`/`limit` filters, `GET /api/feed` with `after`/
`limit`/`wait`, `POST /api/events`, `DELETE /api/events`,
`GET /api/sources`, `GET /healthz`, `GET /version`, `GET /webkit/`. CLI:
`events serve`, `emit`, `list`, `purge`, `mcp`, `version`. MCP tools:
`events_query`, `events_sources`, and `events_emit`; every response carries a
`url` the human can open. There is no purge tool, so an agent can record
history but not erase it. Config surfaces are flags and their environment
mirrors: `--port` (`EVENTS_PORT`), `--base-url` (`EVENTS_BASE_URL`), and
`--workdir` (`EVENTS_WORKDIR`). The caps and keep window are serve flags with
no environment mirror (`config.md`).
