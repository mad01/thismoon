# ADR-0053: csl keeps the embedding model in Ollama and the code vector index in the daemon, and a bulk index run unloads the model and stops the daemon

**Date:** 2026-07-11
**Status:** Retired

`services/csl` left this repository for its own, and this decision moved
with it: it is now `code-search-local ADR-0003` in the
[mad01/code-search-local records](https://github.com/mad01/code-search-local/tree/main/docs/adr).
Nothing here implements it any more.

**Scope:** `services/csl`: the Ollama embedder
(`internal/semantic/ollama.go`), the search daemon (`internal/daemon`),
the semantic builds in `internal/cli/index.go`,
`internal/cli/index_docs.go` and `internal/syncer`, and semantic search in
`internal/mcpserver/tools_semantic.go` and
`internal/web/semantic_search.go`. Recorded from the code on 2026-12-06;
the decision is older.

## Context

Semantic search needs two things in memory: the embedding model, to embed
the query, and the vector stores, to rank against. csl bundles no model.
It sends text to Ollama over HTTP, and Ollama owns model lifetime and the
GPU. Other Ollama consumers share the same scheduler. csl moved to Ollama
on 2026-07-11 (#54); before that it embedded in process.

Ollama keeps a model loaded for the `keep_alive` time a request asks for.
The first query after the model is unloaded pays a load of a second or
two.

The search daemon starts on demand, keeps the lexical index open across
queries, and exits after an idle timeout (`daemon.idle_timeout_minutes`,
10 by default). The daemon parts below came with the import of csl into
this repo on 2026-07-07.

The alternatives were not recorded.

## Decision

- Every embed and query request asks Ollama for a 20-minute
  `keep_alive`, so interactive queries reuse a warm model. Closing the
  embedder does not unload it.
- A bulk index run unloads the model when it ends, with `keep_alive` set
  to 0. That covers `csl index --semantic` and `--semantic-all`,
  `csl index --docs`, and the semantic and docs passes of the sync engine
  (`csl sync`, the `csl web` refresh). The docs builds unload only when
  they embedded a file.
- The daemon loads the code vector index once, at startup, and only when
  `semantic.enabled` is true. A missing index or model leaves semantic
  search off there; lexical search still serves.
- Semantic search goes to the daemon first. The MCP tool and the web
  service start the daemon through the lexical index dir, as lexical
  search does, and query it. Only when no daemon answers do they load the
  stores in process for that one query. Any other daemon error is
  returned.
- A rebuild of the code vector index shuts the daemon down, best-effort,
  so the next query starts a fresh daemon that loads the new index. A docs
  build does not: the daemon does not hold the docs stores, and
  `csl_docs_search` loads them on each call.

## Consequences

- After a bulk run, the next semantic query pays a model load.
- After a rebuild of the code vector index, the next query also pays a
  daemon start and an index load.
- What would make the decision worth revisiting was not recorded.
