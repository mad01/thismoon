# operating events

events is the local event/audit log: producers record what happened on the
machine, and one filterable timeline serves the human and the agent. events
is a log: it pushes nothing, tracks no reader and takes no acknowledgement;
readers follow it with their own cursor. There is no ticker and no
notification.

## how it runs

A single `events serve` process is the only writer. It owns the store and
serves the JSON API plus the web timeline on localhost (default
{{.BaseURL}}). Everything else is a thin HTTP client over that API: the CLI
commands (`emit`, `list`, `purge`) and the MCP server, a stdio shim spawned
as `events mcp`. The shim being up says nothing about the service: every tool
call it handles is a live HTTP request to serve, and it fails when serve is
down. Machines usually also route http://events.this to serve via the local
domain front door. If the localhost port answers but the .this host does not,
the router is the problem, not this service.

Producers are other processes. Sibling tools cannot import this component's
internal packages, so they emit by POSTing JSON to `/api/events`; the CLI and
the `events_emit` MCP tool go through the same handler. An emit must land
before the producing process exits: a fire-and-forget goroutine in a
short-lived CLI dies with the process before the POST completes. Producers
emit synchronously with a short timeout and treat a failed emit as non-fatal.

Readers follow `GET /api/feed`: the events with a kind, oldest first after
the cursor the reader keeps. serve keeps no cursor and does not know who
reads. A read with `wait` holds until an event with a kind is stored, up to
60s, and every held read returns when serve shuts down.

## where state lives

The store is one append-only JSONL file per source under
{{.StorePath}}/sources/ (override with EVENTS_WORKDIR), one JSON event per
line, oldest first. Each source keeps its newest `--per-source-cap` events
in memory: 500 by default, 2,500 under the ralph recipe. An older event with
a kind also stays until it is 168h old, up to 20,000 events
with a kind per source (`--kind-keep`, `--kind-cap`). The cut runs at each
append to the source and at load. A file that outgrows 1.5x the events its
source holds is compacted, rewritten atomically from memory. The store drops
events past these limits by design, not by accident.

{{.StorePath}}/feed-lost.json holds the lost mark, `{"lost_id":"<event id>"}`:
the newest id of an event with a kind that left the store, cut by these
limits or purged. serve writes it atomically when the mark has risen: before
a compaction or a purge erases a dropped event's line, and at start when the
load cut one. A missing file means no mark. An unreadable one (bad JSON, a
lost_id that is not an event id) is logged, counts as a mark at the newest
id loaded, and is written again. A purge whose mark cannot be saved removes
nothing and fails.

## failure modes

Start with `events doctor`: one command runs the reachability, store, and
version-skew checks below and prints one line per check, FAIL lines naming the
cause. The paragraphs here cover what each failure means and what to do next.

Connection refused, or "events serve not reachable": serve is not running.
t-man typically supervises it. Run `t-man list` to see whether the events
agent exists, then `t-man restart events`. For a quick test without t-man,
`events serve` in a spare terminal also works.

A producer's events missing from `events_query`: usually a producer-side emit
problem, not a store problem. Either the producing process exited before its
POST landed (the fire-and-forget failure above) or a testing guard suppressed
the emit. Check `events_sources` first: when the source is absent entirely,
no emit has ever landed, so fix the producer, not the store.

Empty query result: check the filters before concluding loss. `source` must
match exactly. `since` is a time window (`90m`, `24h`, `7d`, or an RFC 3339
time) that drops older events. `after_id` is an exclusive id cursor that
returns nothing when it already points at the newest event. A `since` or
`after_id` of the wrong shape is an error that names the parameter to use,
never an empty result. `events list` takes the same two filters as `--since`
and `--after-id`, with the same errors. The per-source cap drops the oldest
events once a source passes 500, unless they have a kind and are under a week
old.

An emit refused: 400 is an event serve will not take (no source or title, a
bad level, a kind or key outside its pattern; the message names it). 413 is
a body over 512 KiB: put large output in a file and its path in the event.
500 is a fault of the store, such as a full disk. A failed append takes its
line back out of the file; when that fails too, the event stays stored. So
a retry with the same key is safe: it gets 200 with `duplicate: true` and
the first id. A repeat of a source and key is not an error: the CLI prints
the held event's id, notes `already held` on stderr and exits 0.

A feed reader got `gap: true`: an event with a kind left the store before
the reader passed it. Its cursor is below the lost mark, because it read less
often than the keep window, a source passed 20,000 events with a kind, or
someone purged. The events after the cursor are still returned; what was
lost is gone. A reader that wants nothing old starts at `after=head`.

A source that comes back empty after a restart, with the log line `events:
load <source>.jsonl: scan ... token too long`: a known limit. Load reads
lines of at most 4 MiB, and skips the whole file of a source with a longer
line. Its events are not lost yet, but the next compaction of that source
rewrites the file from memory and erases them. Stop serve, take the long line out of the file,
and start serve again. serve refuses bodies over 512 KiB, since a stored
line can be six times its body (JSON writes each `<`, `>` and `&` as
`<`), so it never writes such a line itself; one comes from an older
build or a hand edit.

Event times ahead of the clock: after the clock steps back, serve stamps
each new event one nanosecond past the newest one until the clock passes it
again. That keeps ids rising, so no reader's cursor skips a new event.

## version skew

`events version -o json` reports the build of the binary on PATH. `GET
{{.BaseURL}}/version` reports the build the running serve process came from.
When the `commit` values differ, an old process is still serving after an
upgrade: restart it (`t-man restart events`) and compare again. `events
doctor` runs this comparison as its version-skew check.

## first moves

1. `events doctor`: serve reachable, store readable, and version skew in one pass
2. If serve is unreachable: `t-man list`, then `t-man restart events`
3. On version skew: `t-man restart events`, then `events doctor` again
4. `events list` with no filters, to confirm the store loads and has records
5. List `{{.StorePath}}/sources/`, to confirm the per-source JSONL files exist
6. For a feed reader, `curl '{{.BaseURL}}/api/feed?after=head'` shows the newest id and confirms the feed answers
