# ADR-0036: the csl post-merge hook queues the repo and does not index it

**Date:** 2026-07-07
**Status:** Retired

`services/csl` left this repository for its own, and this decision moved
with it: it is now `code-search-local ADR-0002` in the
[mad01/code-search-local records](https://github.com/mad01/code-search-local/tree/main/docs/adr).
Nothing here implements it any more.

**Scope:** `services/csl/internal/cli/hooks.go`, the git post-merge hook
that `csl hooks install` writes. Recorded from the code on 2026-12-06;
the decision is older.

## Context

A pull in one repo should bring that repo's search index up to date.
Indexing inside the hook means one csl process per pull, and two pulls
at once write `state.json` at the same time.

The alternatives were not recorded.

## Decision

- The hook only appends the repo path to a queue file.
- `csl index --drain` or `csl sync` indexes every queued repo in one
  process.

## Amendment (2026-08-29)

The queue path is written into the hook when it is installed. The hook
runs in a bare git environment where csl may not be on PATH, so it
cannot ask csl where the queue is.

## Consequences

- A pulled repo stays on its old index until the next drain or sync.
- No two hook runs write `state.json` at the same time.
- A change of the queue path needs `csl hooks install` again. The hook
  marker carries a version so the install can replace an older hook.
- What would make the decision worth revisiting was not recorded.
