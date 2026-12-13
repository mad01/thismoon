# ADR-0061: events is a log, and readers follow it with their own cursor

**Date:** 2026-12-12
**Status:** Accepted

**Scope:** `services/events`: the event record, the store's retention and
feed, and the HTTP API. ADR-0037 still holds.

## Context

Independent workflows need to follow what happened on the machine: an event
from one tool starts work in another. The first reader is the flows service
in this repo. events was an archive. A query returned events newest first,
and each source kept its newest 500. A busy source could cut an event before
anyone had read it, with no sign of the loss. Nothing in an event
told a reader which events to act on, and a producer that posted twice
recorded two events.

The ways to keep an event until a reader has read it:

- A low-water mark per reader. The store would learn its readers, and a dead
  reader would pin the store until someone noticed, so it needs a time limit
  anyway.
- A setting per source that marks it as followed. Someone has to register
  each source, and a forgotten one loses events with no sign.
- Keep the events that carry a kind by age. The kind is the producer's own
  statement that readers want the event.

The ways to read in order: `order=asc` on `GET /api/events`, or a new route.
The first changes a response three clients read (the page, the CLI and the
MCP), and a reader needs a cursor and a loss flag beside the events.

## Decision

- events is a log: it pushes nothing, tracks no reader and takes no
  acknowledgement; readers follow it with their own cursor.
- An event may carry a `kind`, what happened, and a `key`, which names one
  event. A source holds one event per key: a second post with the same
  source and key records nothing and answers with the first event's id. An
  event with no key is never deduplicated.
- `GET /api/feed` returns the events with a kind above the reader's cursor,
  in id order across all sources, with the cursor to pass next and a `gap`
  flag. A read may wait for the next event. The reader keeps its cursor;
  serve keeps none.
- A source keeps its newest 500 events, as before. An event with a kind is
  also kept until it is a week old, up to 20,000 per source. Both limits are
  serve flags. The events recipe runs serve with the first set to 2,500, so
  a source's events without a kind reach back about a month.
- An event with a kind that leaves the store, cut by those limits or purged,
  raises a lost mark. The mark is saved before the event's line is erased
  from disk. A reader whose cursor is below the mark gets `gap: true`.
- An event is stamped `max(now, last + 1ns)`, so ids always rise and a new
  event never sorts below a cursor serve has handed out.

## Consequences

- Delivery is at least once. A reader that stops between handling an event
  and saving its cursor reads the event again, so it must handle a repeat.
- A reader that reads at least once per keep window, from a source under the
  cap, loses nothing. A breach shows as `gap`, and what to do about it is the
  reader's call.
- The store is larger: a source holds up to 20,500 events in memory, where
  it held 500. With the recipe's cap of 2,500 that is 22,500.
- Ids are stamps that always rise, not readings of the clock. After the
  clock steps back, new events carry times just past the newest one until
  the clock passes it.
- Nothing is pushed. A reader that wants to act soon holds a feed read open
  and reads again when it returns.
- A reader that needs redelivery or an acknowledgement would make events a
  queue. That need, or a store that outgrows memory, is the reason to come
  back to this.
