# ADR-0049: a worklog write succeeds once it is committed locally, and a failed clone or push only warns

**Date:** 2026-08-21
**Status:** Retired

`tools/worklog` left this repository for its own, and this decision moved
with it: it is now `worklog ADR-0002` in the
[mad01/worklog records](https://github.com/mad01/worklog/tree/main/docs/adr).
Nothing here implements it any more.

**Scope:** `tools/worklog/internal/store` and its two frontends,
`tools/worklog/internal/cli` and `tools/worklog/internal/mcpserver`.
Recorded from the code on 2026-12-06; the decision is older.

## Context

The worklog store is a local git repo. Since 2026-08-21 (#166) it can also
have an upstream, set today by `remote.url` (2026-08-29): worklog clones it
on a fresh machine and pushes after every write. That change kept the store
local-first. A push failure is a warning, and the local write always lands.
The comments at each frontend gave the reason: worklog must keep working
offline, and a tool call must not break because the network is away.

The remote assumes a single writer. There is no merge strategy, and
`worklog sync` is a fast-forward pull and then a push, for a switch of
machines (`tools/worklog/why.md`).

The alternatives were not recorded.

## Decision

- A write (`Checkpoint`, `SetStatus`) succeeds once the item is written
  and committed in the local store. When only the push after it fails,
  the store returns the updated item together with an error that wraps
  `store.ErrPush`.
- Callers treat `ErrPush` as a warning. The command-line interface (CLI)
  prints it on stderr and the command succeeds. The Model Context
  Protocol (MCP) tools `worklog_checkpoint` and `worklog_status` return
  the item with the message in its `warning` field, not a tool error.
- A bootstrap clone that fails (offline, a bad URL) does not stop a
  command. The CLI prints it on stderr as a warning, and the MCP server
  drops it. A write then initializes a local repo with origin at the
  configured URL. With push on, its push reports the remote problem as
  `ErrPush`.
- A failure before the local commit stays an error. That covers a store
  that cannot be made a git repo (the error carries the operating-doc
  hint, ADR-0009), a file write or commit that fails, and a config file
  that exists but cannot be read (ADR-0011).
- `worklog sync` is the step whose job is the remote. It fails on any
  pull or push error, except a remote that has no commits yet.

## Consequences

- Work goes on offline and against a broken remote. The local store and
  the upstream drift apart until a push or `worklog sync` gets through.
- A read through MCP after a failed clone sees an empty store and no
  warning. `worklog_list` and `worklog_search` then add a
  `zero_result_hint` with the number of items stored, so an empty store
  can be told apart from a filter that matched nothing.
- A store that started local after a failed clone has a history of its
  own. When the upstream already holds commits, its pushes and the
  fast-forward pull of `worklog sync` both refuse. A person reconciles
  the two by hand, as for any divergence (`tools/worklog/operating.md`).
- What would make the decision worth revisiting was not recorded.
