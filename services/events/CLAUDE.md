# events, CLI + MCP + web service for a local event/audit log

Go CLI, HTTP server with an embedded webkit web UI, and an MCP server, all over
one append-only JSONL store. Producers (this repo's tools, and Claude) emit
events; you browse the timeline at `http://events.this/` or query it from
Claude. **events is a log: it pushes nothing, tracks no reader and takes no
acknowledgement; readers follow it with their own cursor** (docs/adr/0061).
There is no ticker and no notification.

## Module layout

```
events/
  cmd/events/          - entrypoint (delegates to internal/cli)
  internal/
    cli/               - cobra: root, serve, emit/list/purge (manage.go), mcp, version
    event/             - Event model: validation, source sanitization, time-sortable ID (no I/O)
    store/             - per-source in-memory ring buffers + JSONL persistence (single writer)
    server/            - HTTP API + webkit web page (embedded index.html)
    client/            - HTTP client for serve (used by CLI + MCP)
    mcpserver/         - MCP tools (thin client over the API)
  eventstest/          - Start: the real handler over a temp store, for other components' tests
  Makefile             - part of module github.com/mad01/thismoon (no own go.mod)
```

## How it works

### Single-writer architecture (load-bearing)

To avoid two processes racing on the JSONL files, **`events serve` is the only
writer**:

- `events serve` owns the store (per-source in-memory ring buffers guarded by a
  mutex, each persisted to `~/.local/share/events/sources/<source>.jsonl`). It
  runs the HTTP server (web timeline + JSON API + `/version` + `/webkit/`).
- `events mcp` and the `events` CLI hold no state: they are thin HTTP clients
  to the serve API on `localhost:<port>` (default `7430`). If serve is down,
  calls return "events serve not reachable … (t-man status events)".

The MCP and the CLI never touch the store directly, and neither does the web
page or any other producer. Every write funnels through serve, so there are no
file locks.

Producers reach serve three ways: the `events` CLI (`events emit`), the
`events_emit` MCP tool, or a direct `POST /api/events`. That's the path other
tools in this repo use, since they can't import this module's `internal/`
packages across component boundaries. Go code posts through `kit/notify`: the
Emit functions drop a failure, `Send` returns it, and `notify.Event` carries
the optional `Kind`, `Key` and `Data`. `Emit`, `EmitSync` and
`EmitSyncWithin` take a whole `notify.Event`; the `EmitEvent` forms take
positional fields and post no kind. The kinds the producers in this repo
send are listed in `README.md`, "Kinds the producers send".

Readers follow `GET /api/feed` (below) with a cursor they keep themselves. A
test in another component gets a real serve from `eventstest.Start(t)`: the
handler over a store in `t.TempDir()` on a loopback server, returning its
base URL. Cleanup ends any held feed read first.

## Data model & storage

### Store layout

```
~/.local/share/events/
  sources/
    deps.jsonl        # one JSON event per line, oldest first
    reminder.jsonl
    sandbox-watch.jsonl
  feed-lost.json      # the lost mark: {"lost_id":"<event id>"}
```

- Per-source **cap** (default 500): a source keeps its newest 500 events,
  with a kind or not. An older event with a kind also stays until it is
  `--kind-keep` old (default 168h), while the source holds no more than
  `--kind-cap` events with a kind (default 20000). So a source holds at most
  20,500 events. The cut runs at each append to that source and at load.
- Each append is an O(1) line append. When a file grows past 1.5 times the
  events its source holds (at least the cap) it is compacted: rewritten
  atomically (temp + rename) from memory. This is the "individually rotated"
  per-source log.
- **Global cap** (default 1500): the max events one query or feed page
  returns across sources.
- `feed-lost.json` holds the newest id of an event with a kind that left the
  store, the mark `gap` is read against. `operating.md` says when it is
  written and what an unreadable one does.
- Load reads lines of at most 4 MiB, and a longer line makes it skip that
  source's whole file. serve refuses a POST body over 512 KiB with 413, so it
  never writes such a line (`maxEmitBody` in `internal/server`).

### Event model

```go
Event{ ID, Time, Source, Component, Level, Kind, Key, Title, Message, Tags, Data }
```

- `ID` is time-sortable (`"%020d-%04x"` of unix-nanos + 2 random bytes), so
  lexical order == time order. It is the cursor for `after_id` polling and
  for the feed.
- `Time` is stamped server-side at ingest (UTC); producers don't set it. The
  stamp is `max(now, last + 1ns)`, where last is the time of the newest id
  the store has stamped or loaded, so ids always rise. When the clock steps
  back, new events carry times one nanosecond apart, just past the newest
  event, until the clock passes it again. No new event sorts below a cursor
  serve has handed out.
- `Source` and `Title` are required. `Level` is `info` (default), `warn`, or
  `error`. `Component`, `Message`, `Tags`, `Data` (opaque JSON) are optional.
- `Kind` (optional) says what happened, a name readers match on, such as
  `demo.done`: 1 to 64 of `a-z`, `0-9`, `.`, `_`, `-`, starting with a letter
  or digit. Only events with a kind reach the feed.
- `Key` (optional) names one event: 1 to 128 of the same characters, so a key
  can be part of a `kit/workflow` run id. A value outside either pattern is a
  400, never rewritten.
- A source holds one event per key. A second post with the same source and
  key records nothing and answers 200 `{"id":"<first id>","duplicate":true}`.
  Once the keyed event leaves the store (cut or purged), its key is free
  again. An event with no key is never deduplicated. Load keeps the later of
  two lines with one key.

## Sandbox access

`spec.access` in `service-info.yaml` declares what `events serve` may reach
under srt. `make sandbox-settings` renders it to
`recipes/events/events.srt.json`, which CI diffs, so change the manifest and
never the JSON. Authoring guide: `docs/SANDBOXING.md`, "Declaring access".

## Build / install / test

```bash
make build    # ./events binary (build metadata via ldflags, from ../../buildinfo.mk)
make install  # build + cp to ~/code/bin/events + adhoc codesign
make test     # go test ./...  (hermetic: t.TempDir + injected clock, never touches real $HOME)
```

## HTTP API

- `GET  /`              : webkit-chromed, client-rendered timeline (newest-first; live-tailing; infinite scroll)
- `GET  /api/events[?source=&level=&kind=&q=&since=&after_id=&before=&limit=]` : JSON array, newest-first. `kind` is an exact match; events with no kind never match it. `since` is a time window in the grammar moondb uses (`kit/timespan`: a span before now such as `90m`, `24h`, `7d`, or an RFC 3339 time). It keeps events stamped at or after it. `after_id`/`before` are exclusive ID cursors: newer-than for tailing, older-than for paging. A `since` that is an event id is read as `after_id`, so pollers written before `after_id` existed keep working. A value of the wrong shape is a 400 whose message names the parameter that fits.
- `POST /api/events`    : emit one event (JSON body with `Content-Type: application/json`, else 415). It answers 201 `{"id":"…"}` for a new event, and 200 `{"id":"…","duplicate":true}` when the source already holds the key. A refused event is a 400 and a body over 512 KiB a 413. A fault of the store is a 500, and a retry with a key is safe. A failed append takes its line back out of the file. If that fails too, the event stays stored, so the producer sees 500 and a keyed retry gets the duplicate answer.
- `GET  /api/feed[?after=&limit=&wait=]` : `{"events":[…],"cursor":"<id>","gap":false}`, the stream readers follow. `events` holds only events with a kind and an id above `after`, oldest first across all sources. `after` is empty (from the oldest event held), an event id, or `head`: no events and the cursor at the newest id, where a new reader starts. `limit` is 1 to 1000, default 200, never above `--global-cap`. `cursor` is the `after` to pass next. On a full page it is the last event's id. Otherwise it is the newest id the store has stamped, so a cursor stays fresh on a quiet stream, or `after` on an empty store. `wait` (a Go duration up to `60s`) holds a read that has nothing to return until an event with a kind is stored; a plain event does not wake it. At the wait limit it returns no events and a fresh cursor, and at shutdown it returns at once. A value of the wrong shape is a 400 naming the parameter.
  - Delivery is at least once: a reader saves the cursor after it handles a page, and handles a repeat.
  - `gap` is true when `after` is below the lost mark, the newest id of an event with a kind that left the store, cut by retention or purged. A cursor at or above the mark missed nothing, and an empty `after` has read nothing, so neither is a gap; a plain event's id is a cursor like any other. The rule holds across a restart. serve saves the mark to `feed-lost.json` before a rewrite or a purge erases a dropped event's line. Load cuts each line still in its file again, events that aged out while serve was down included, which raises the mark again. An unreadable `feed-lost.json` counts as a mark at the newest id loaded. A source file load cannot read at all is skipped with a log line, and its events leave no mark (`Feed` in `internal/store`).
- `DELETE /api/events?source=<s>[&before=<id>]` : purge a source (all, or only events with id <= cursor); returns `{"purged":n}`
- `GET  /api/sources`   : `[{"source":"…","count":n}]`
- `GET  /version`       : the four-key build metadata object (`version`, `commit`, `tag`, `build_time`)
- `GET  /healthz`       : `200 ok`
- `GET  /webkit/`       : shared chrome

Every route sits behind `guard` (`internal/server`, `httpserve.LocalOnly`,
docs/adr/0011): a `Host` that is not `localhost`, `127.0.0.1` or `[::1]`
with serve's port is a 403, and so is a POST or DELETE from another origin.
Producers send no `Origin`, so they pass; a test that sends requests
through an `httptest.NewRecorder` calls `routes()`, since the Host check
needs a listener's address.

## Commands

CLI surface beyond `serve`/`mcp`: thin HTTP clients to `events serve`, one call
per HTTP endpoint above:

```bash
events emit --source deps --title "3 advisories" --level warn \
  --tag repo=catalog --message "OSV flagged 3 packages"

events emit --source demo --title "build 42 done" --kind demo.done --key build.42

events list --source deps --level warn --limit 20
events list --kind demo.done                # exact match on the kind
events purge --source deps                  # drop a whole source
events purge --source deps --before <id>    # or only events at/before a cursor
events version [-o json]                    # bare git sha; -o json prints the full build metadata object
```

`events emit` prints the id on stdout. On a duplicate it prints the held
event's id, notes `already held: …` on stderr and exits 0. There is no feed
command: a reader calls `GET /api/feed`.

The log is append-only in normal operation, but junk happens (e.g. test events
leaked before the `testing.Testing()` guards existed). `events purge --source X
[--before <id>]` deletes events: without `--before` the whole source goes
(memory + JSONL file); with a cursor only events at/before it. Deliberately CLI
+ API only; no MCP tool, deletion stays human-triggered.

## MCP tools

- `events_query(source?, level?, kind?, q?, since?, after_id?, limit?)` → `{events: Event[], url}`:
  newest-first; the primary tool for debugging what happened. `kind` is an
  exact match; events with no kind never match it. `q` is a
  case-insensitive substring matched against title, message, component, or
  tags; `since` is a time window (`24h`, `7d`, or an RFC 3339 time), the same
  grammar `moondb_sessions` takes; `after_id` is an event id (exclusive), for
  polling new activity. A bad `since` or `after_id` is a tool error naming the
  parameter to use. On zero results, `zero_result_hint` gives `since_time` and
  `after_id_time`, the times the two bounds resolved to. Call
  `events_sources` first to see which sources exist.
- `events_sources()` → `{sources: [{source, count}], url}`: every source with
  its current event count, sorted by name.
- `events_emit(source, title, level?, component?, message?, tags?, kind?, key?)` →
  `{id, duplicate?, url}`: records an event; `source` and `title` are
  required. On a repeat of a source and key, `id` is the held event's and
  `duplicate` is true.
- `events_doctor()` → the `kit/doctor` report: run the same checks as `events
  doctor` (serve reachable, store readable, no version skew) and return them as
  JSON. It's for a client that can call a tool but has no shell.
- No `events_purge` tool. Purge is deliberately CLI + API only, so deletion
  stays human-triggered.

Every response carries `url`: the configured `--base-url` (typically
`http://events.this/`), falling back to `http://localhost:<port>`, a link the
human can open to see the timeline.

## Shared UI: webkit

The web page chrome (`<wk-header>` + theme/font/size controls) and components
(`<wk-card>`, `<wk-badge>`, `<wk-search>`, `<wk-seg>`, `<wk-page-header>`) come
from the in-module package **`github.com/mad01/thismoon/webkit`**, mounted at
`GET /webkit/` via `webkit.Mount(mux)`. events is a webkit consumer like the
other services in this repo. There is no pin or bump step: the binary compiles
against the webkit committed alongside it, so a webkit change ships at the next
build.

### How webkit is mounted

```go
import "github.com/mad01/thismoon/webkit"
webkit.Mount(mux) // mux.Handle("GET /webkit/", webkit.Handler()) - serves webkit.css/.js + /webkit/boot.js + /webkit/version
```

`internal/server/server.go`'s `Handler()` calls `webkit.Mount(mux)` alongside
the events routes.

### Header markup (events)

```html
<wk-header brand="events" title="Events"><a data-nav href="/webkit/themes">Themes</a></wk-header>
```

The Themes nav link opens the palette picker webkit serves at `/webkit/themes`,
since the browser stores the choice per origin. `webkit.js` injects the full
control set (font · fixation · size ± · reload · theme). Don't add those
controls manually.

### Per-repo changes

- The timeline is client-rendered and paged: `index.html` fetches
  `/api/events` in 200-event pages, appends older pages with
  `?before=<oldestLoadedId>` as a sentinel at the bottom scrolls into view,
  and live-tails with `?after_id=<newestId>` every 7s. Active filters go to the
  API (one request per selected source chip, merged client-side) so matches
  older than the loaded window still surface; a filter change resets the
  window. All event text is set via `textContent`/`createElement`, never
  `innerHTML`; events come from untrusted producers.
- A run of 3+ consecutive same-source events within a 60s window collapses into
  one expandable burst card. Filters (`q`, `level`, active source chips) live
  in the URL, so a filtered view can be reloaded or bookmarked.
- events was already client-side before this became the repo-wide convention
  (see `docs/adr/0005-webkit-client-side-rendering.md`). Don't re-add
  palette/topbar/theme CSS locally; it lives in webkit only.

### Version check

`GET /webkit/version` → `{"module":"github.com/mad01/thismoon/webkit","version":"<hash>"}`:
confirms which embedded webkit assets the running events server serves.

## Gotchas

- **Wave 0 builder.** Builds before the consuming repo's agent-sync recipe (wave 1) registers the MCP.
- **Runtime debugging lives in `operating.md`** (embedded in the binary,
  printed by `events docs`): serve-must-be-running, store layout, failure
  modes, version-skew checks. Keep those facts there, not here.
- **MCP is unsandboxed**: it's first-party code that only makes HTTP calls to
  localhost, so it runs without a sandbox wrapper, same as `reminder` and
  `worklog`.
- **Codesign for the binary.** `make install` strips xattrs and re-signs (macOS
  kills adhoc-signed binaries with drifted provenance).
- **Version probe.** `GET /version` and `events version -o json` both return
  the shared four-key build metadata object (`version`, `commit`, `tag`,
  `build_time`, every key present and `""` when unknown) from
  `github.com/mad01/thismoon/buildinfo`, the cross-tool convention `ralph` and
  `status` use to probe the build a sibling tool is running. Plain
  `events version` stays a bare token.

## See also

- Recipe: `recipes/events/recipe.toml` (+ `recipes/events/CLAUDE.md`)
- Route: the consuming repo's `recipes/d-man/routes.toml` overlay (`events` → 7430; docs/adr/0006)
- MCP registration: the consuming repo's agent-sync `servers.json` (entry `events`, command `events mcp`; worked example `examples/dotfiles/recipes/agent-config/`)
- ADR: `docs/adr/0005-webkit-client-side-rendering.md` (events was already client-side)
