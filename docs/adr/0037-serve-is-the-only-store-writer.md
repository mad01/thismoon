# ADR-0037: in events, deps and moondb, only the serve process writes the store

**Date:** 2026-07-05
**Status:** Accepted, amended 2026-12-12

**Scope:** `services/events`, `services/deps`, `services/moondb` and
`services/flows`: the `serve` command, the store, the HTTP client, the MCP
server and the CLI of each. Recorded from the code on 2026-12-06; the
decision is older.

## Context

Each of these services keeps its state in files under its workdir. Several
processes run from one binary: `serve` as a background agent, an MCP server
per agent session, and CLI commands. Two processes that write the same
files race.

The root `CLAUDE.md` keeps stores as plain JSON or JSONL files with a
single-writer serve.

moondb has a second need. Capture runs inside the agent session on every
edit and must not slow the session or fail it. Storage needs one process
that derives content, deduplicates it and links it to commits without
racing other writers.

The alternatives were not recorded.

## Decision

- `serve` is the only process that writes the store.
- The MCP server and the CLI hold no state. They are HTTP clients of serve
  on localhost. While serve is down, their calls fail with an error that
  says serve is not reachable.
- A command that changes state asks serve over HTTP, or in moondb writes
  to the spool. It never opens the store to write.
- A read-only check may open the store: each `doctor` checks that the
  store is readable, and deps' doctor reads the scan file.

The services differ in what else serve alone does:

- **events.** Producers post events to serve's API. Nothing else touches
  the per-source JSONL files.
- **deps.** serve is also the only process that reaches the network (the
  Open Source Vulnerabilities (OSV) database, the package registries,
  jsDelivr, github.com) and the only one that fires notifications. The CLI's scan, check and notify commands ask serve to do
  the work.
- **moondb.** The commands that capture (`record`, `import`, `sessions
  hide` and `sessions show`) write envelopes to a spool directory, not to
  the store. serve drains the spool. The HTTP API has no write route.
  `record` reads the store's `objects/` only to skip shipping a chunk the
  store already holds.

## Consequences

- No file locks between processes. The web page, the CLI and the MCP read
  the same state.
- serve must run for the CLI and the MCP to work. In moondb, capture still
  works while serve is down: an envelope stays in the spool until serve
  has ingested it, so nothing is lost.
- The root `CLAUDE.md` names one reason to revisit plain-file stores: a
  store that outgrows memory. What else would make this decision worth
  revisiting was not recorded.

## Amendment (2026-12-12)

flows follows the same rule. `flows serve` is the only process that writes
its state directory: the run stores, `limits.json` and `cursor.json`. The
CLI asks serve over HTTP, and `flows doctor` only checks that the
directory opens and lists its run directories. flows adds one lock: serve
holds `serve.lock` in the state directory while it runs, so a second serve
on the same directory stops at once instead of running the same steps
again.
