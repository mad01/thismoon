# why events

## The problem

The platform's components do things in the background (dependency scans,
blocked commits, sandbox denials) and the traces scatter across per-process
logs or vanish entirely. A macOS notification is gone the moment it is
dismissed. When something looks wrong, "what happened on this machine in the
last day" has no single answer: you grep several log files and reconstruct a
timeline by hand. events gives every producer one place to record a tagged
event and gives the human and the agent one filterable timeline to read.

## Why its own service

An event log is cross-cutting by nature: every component produces events, so
it cannot live inside any one of them. The monorepo makes this concrete:
components cannot import each other's internal packages, so the only way for
sibling tools to write to a shared log is over HTTP. This means a running
process must own the store and expose `POST /api/events`. That same process
serves the timeline and the MCP tools, so the CLI, the web page, and the agent
all read the identical log. A file-based log without an owning process would
put every producer in a write race.

## Why this shape

Single-writer first: `events serve` is the only process that touches the
files. The CLI and MCP tools are thin HTTP clients, and other components emit
by POSTing JSON. Every write funnels through one process, so there are no file
locks. The store is an append-only per-source JSONL log: one file per source,
one JSON event per line, an O(1) append per event. It keeps a per-source ring
cap in memory, with atomic compaction once a file outgrows it. The result is
bounded disk and memory, and plain files that outlive the service if it is
removed. Event IDs are time-sortable, so lexical order is time order and the
ID doubles as the polling cursor.

Above all, events is a log: it pushes nothing, tracks no reader and takes no
acknowledgement; readers follow it with their own cursor (docs/adr/0061). It
never fires a notification. Alerting stays with the producer (deps fires its
own banner), while events keeps the durable record. A workflow that must act
on what happened reads the feed: the events with a kind, oldest first after
its cursor. They are kept for a week by default, so a reader that was down
can catch up, and a `gap` flag says when one left the store unread.

The timeline renders client-side from the JSON API, the repo-wide convention
recorded in `docs/adr/0005`. events was already built that way before the
convention landed.

## Non-goals

events does not notify, schedule, or trigger anything; there is no ticker.
A reader that starts work from an event does so on its own side. It is not a
queue with redelivery: serve knows no reader, keeps no cursor and takes no
acknowledgement, so a reader that crashes reads from its own saved cursor
again. Retention is deliberately bounded, by the per-source cap and by how
long an event with a kind is kept, so it is not an unbounded archive. And deletion stays human-triggered: purge exists
only on the CLI and the HTTP API, never as an MCP tool, so an agent can record
history but cannot erase it.
