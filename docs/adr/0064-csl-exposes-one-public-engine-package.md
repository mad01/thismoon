# ADR-0064: csl's import surface is one public package, services/csl/engine

**Date:** 2026-12-18
**Status:** Retired

`services/csl` left this repository for its own, and this decision moved
with it: it is now `code-search-local ADR-0004` in the
[mad01/code-search-local records](https://github.com/mad01/code-search-local/tree/main/docs/adr).
Nothing here implements it any more.

**Scope:** `services/csl/engine`, and which csl packages another Go module
may import. Applies the additive-only rule of ADR-0011 to this package.

## Context

Other Go modules want csl's lexical search in their own process: index a
set of checkouts, then search, count and read them. Every csl package sat
under `services/csl/internal`, which Go lets only csl itself import.
Apart from wrapping `internal/lexical`, the options weighed were not
recorded.

## Decision

- csl exposes `services/csl/engine` and no other package. The rest stays
  under `internal/`, so csl's CLI, its Model Context Protocol (MCP) server,
  `csl web` and the search daemon can change it freely.
- The engine wraps `internal/search`, not `internal/lexical`.
  `internal/lexical` imports the search daemon, so wrapping it would pull
  the daemon into every importer.
- The caller names the index directory and the repos in `engine.Options`.
  The package reads no config file, no state directory and no environment
  variable of its own.
- Search and Count stay inside the caller's repos. `Open` builds one
  anchored repo filter over the exact names, and every search and count
  must also match it. So the index directory may hold other repos' shards,
  and a csl install can share it. The engine deletes no shard.
- Exported signatures are additive-only, the rule ADR-0011 sets for `kit`.
  A new type, field, method or function may come. Nothing exported changes
  shape or goes away.
- No `internal/` type and no zoekt type appears in an exported signature,
  so neither becomes part of the contract.
- `engine/deps_test.go` guards the boundary. It fails when the package
  depends on the daemon, semantic search, `internal/lexical`, the CLI, the
  MCP server, `csl web` or cobra.

## Consequences

- An importer needs cgo, since the tree-sitter grammars are compiled from
  C. It also needs the git binary on PATH and a unix system.
- Semantic search, `csl ask`, the outline and config discovery are not
  exported. Each would need its own decision to join the surface.
- csl's own CLI, MCP server and `csl web` do not use the engine yet. They
  still call `internal/` directly, so the engine's tests are its only
  caller in this repo.
- A change an importer needs that cannot be additive means a new package
  or a new record, not an edit in place.
