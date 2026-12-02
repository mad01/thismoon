# Semantic search

How csl's meaning-based search works: what lexical and semantic search each
are, how the semantic index gets built, and what happens on a query. It also
covers how to run a different embedding model per machine.

## Lexical vs semantic, in general

The two backends answer different questions.

**Lexical search** matches the literal text you typed. An indexer (zoekt
here) builds an inverted index, a map from trigrams to the files and
positions where they occur. So a query like `Fingerprint` or `f:.*\.go$ retry`
becomes a handful of index lookups instead of a scan. Lexical search
is exact, fast, and cheap; its results are easy to trust because a match
*is* the string you asked for. Its weakness is vocabulary: it only finds
what you can name. If the code calls it `RepoState` and you search for
"checkout status", lexical search returns nothing.

**Semantic search** matches meaning. An embedding model is a neural network
trained so that texts with similar meaning land near each other. It maps
each piece of code to a vector (a list of a few hundred to a few thousand
floats). At query time your question goes through the same model, and search
becomes geometry: find the stored vectors closest to the query vector,
usually by cosine similarity. This is why "compute a hash of a repo's git
state" can find a function named `Fingerprint` that never contains the word
"hash". The trade-offs are the mirror image of lexical. The model ranks
results by a learned notion of similarity rather than an exact match.
Quality depends on what the model was trained on (a model that never saw
code ranks code poorly). Building the index costs real compute because
every chunk must pass through the model once.

Neither wins outright, which is why csl also has **hybrid search**: run
both backends, then fuse the two ranked lists with Reciprocal Rank Fusion
(RRF). Each result scores `1/(k + rank)` summed across the lists it
appears in. Exact-term queries ride the lexical list; paraphrased queries
ride the semantic list; results both backends agree on rise to the top. See
[architecture.md](architecture.md) for the fusion details.

Rule of thumb: reach for lexical when you know the identifier, semantic
when you know the behavior, hybrid when you're not sure which you have.

## How indexing works

`csl index --semantic-all` (or the per-repo `--semantic --repo <name>`)
builds the vector index in three steps per repo:

Before any of them, csl decides which files are worth embedding at all
(`internal/semantic/index.go`). The candidate list is `git ls-files` — only
tracked files, so anything gitignored never reaches the chunker; non-git
directories fall back to a filesystem walk. A tracked file is then dropped
when it sits in a build or vendored tree (`.build`, `DerivedData`, `Pods`,
`target`, `node_modules`, `vendor`, asset catalogs, Xcode project bundles).
It is also dropped when it is a lockfile or ML-model metadata file
(`package-lock.json`, `go.sum`, `tokenizer.json`, `vocab.json`), or when
its extension marks binary or media content. The same goes when it exceeds
1MB, or when a content sniff finds null bytes (compiled binary) or
kilobyte-long lines (serialized data). The rules run on *tracked* files
deliberately. A committed Swift `.build/` directory or a bundled tokenizer
vocabulary is tracked, text, and under the size cap, yet embedding it would
bury real source in retrieval noise.

A repo can extend these rules with a `.cslignore` file at its root: one
glob per line, `#` comments allowed. Patterns match repo-relative paths.
`*` stops at path separators and `**` crosses them. A trailing `/` covers
the whole tree under a directory, and a leading `/` anchors the pattern to
the repo root (unanchored patterns match at any depth). So `models/` drops
every file under any `models` directory, and `/docs/generated/` only the
root-level one. Unlike the built-in rules above, `.cslignore` applies to
both indexes — matched files are excluded from lexical (zoekt) search and
from semantic embedding.

`csl semantic files [path]` prints the decision for every tracked file
under a path; `--skipped` shows what was filtered and why, including
`.cslignore` matches.

1. **Chunking.** Each source file is split into chunks
   (`internal/semantic/chunk.go`). For languages with a tree-sitter
   grammar, chunks follow declarations — a function, method, or type with
   its body — so a vector corresponds to a unit a human would recognize.
   Oversized declarations are split, and files without a grammar fall back
   to fixed windows (120 lines, 20 overlap). Each chunk carries a
   breadcrumb (repo, path, symbol) plus its body, capped at 6000
   characters.
2. **Embedding.** csl sends the chunks in batches to an Ollama server's
   `/api/embed` endpoint (`internal/semantic/ollama.go`). csl bundles no
   model; Ollama owns model loading, GPU use, and lifetime. Every request
   pins `num_ctx` and `num_batch` to 8192 tokens so large chunks are
   neither truncated nor crash the runner. Bulk runs unload the model
   when they finish so it doesn't squat in memory.
3. **Storing.** Vectors land in one gob file per repo under
   `semantic-index/` in csl's state directory, alongside each file's content hash, the
   chunker version, and the vector dimensionality.

Re-runs are incremental: a file whose content hash is unchanged is skipped
entirely, so a rebuild after touching one file re-embeds one file. Two
recorded invariants force a wider rebuild automatically. If the store's
chunker version doesn't match the binary's, or its dimensionality doesn't
match the configured model's, the store is dropped and the repo re-embedded
from scratch. Stale vectors are never silently mixed with fresh ones.

When `semantic.sync: true` is set, `csl sync` runs the same per-repo
embedding pass over repos whose lexical index changed, best-effort, after
the pull.

## When local semantic search is worth it

Semantic and hybrid search are **off by default** (`semantic.enabled: false`),
and whether to turn them on is a per-machine decision that comes down to corpus
size. Building the index is the expensive part: every chunk of every tracked
file passes through the embedding model once, and `csl sync` re-embeds changed
repos on top of that. Lexical search has neither cost nor an Ollama dependency,
so it stays the right default at any scale.

As a rough guide, local semantic search stays comfortable up to **~250 repos**.
Below that, the initial `csl index --semantic-all` and the incremental refreshes
finish in reasonable time on a typical developer machine, so turning
`semantic.enabled: true` on pays off. Well above that, the one-time embed (and
every refresh after it) is too much compute to run locally: the build takes too
long and starves everything else on the machine.

For a corpus past that point, keep the machine lexical-only (the default). Or
point `ollama_url` at a beefier machine and run the bulk build there (see
[Choosing and changing the model](#choosing-and-changing-the-model)) so the
heavy embedding happens off your laptop while queries stay local.

## How a query works

A semantic query (`csl semantic`, `csl_semantic_search`, the web UI, or the
semantic half of hybrid) does the inverse of indexing, once:

1. The query string is embedded through the same Ollama model. For
   instruction-tuned models (the qwen3-embedding family) csl prepends a
   retrieval instruction to the query — those models rank better when the
   query states its task — while documents are always embedded bare.
   Models without instruction tuning get the bare query; the prefix would
   be embedded as literal text and hurt ranking.
2. The query vector is compared against every stored chunk vector by
   cosine similarity, in-process — the model sees only the query, never
   your code, at search time.
3. The top-k chunks are expanded back to source snippets with their
   repo/path/line positions.

The daemon serves this from stores it holds in memory when
`semantic.enabled: true`; otherwise the caller loads the stores for that
one query. Either way the expensive part is the single query embed —
milliseconds once the model is warm. Ollama keeps the model resident for 20
minutes after a request (`keep_alive`). So the first query after idle pays
a model load of a second or two and the rest of the session doesn't.

Lexical queries never touch the model or Ollama; with `semantic.enabled`
off, csl has no Ollama dependency at all.

## Choosing and changing the model

The embedding model is per-machine configuration, not a build decision:

```yaml
semantic:
  enabled: true
  ollama_url: http://localhost:11434     # default
  embed_model: unclemusclez/jina-embeddings-v2-base-code:f16  # default
  dim: 1024                              # must match the model's output
```

Change `embed_model` and `dim`, pull the model (`ollama pull <model>`), and
run `csl index --semantic-all`. The dimensionality mismatch against the old
stores triggers the automatic full re-embed described above — no manual
cleanup. The only hard rule: query and index vectors must come from the
same model, which the dim check enforces for you (except between models
that share a dimensionality). After swapping between two 768-dim models,
force a rebuild yourself.

Models that work well here, all served by Ollama:

| Model | Dim | Context | Character |
|---|---|---|---|
| `qwen3-embedding:0.6b` | 1024 | 32k | Strongest code retrieval; too heavy for bulk indexing (MAD-235) |
| `unclemusclez/jina-embeddings-v2-base-code:f16` | 768 | 8k | Default. Code-trained, ~4x faster to index than qwen3 |
| `nomic-embed-text` | 768 | 8k | General-purpose; fine on prose, weaker on code |

Anything you point csl at needs a context window comfortably above the
chunk budget (6000 characters is roughly 1500–2000 tokens); a 512-token
model would silently truncate most chunks. Since `ollama_url` is also
config, the same mechanism reaches a model served on another machine.
That's useful for pushing a bulk index build off a laptop, as long as
queries and index builds keep hitting the same model.

## The docs index

The code index embeds every repo csl finds. The docs index embeds only
what you list: the markdown of a few repos or folders that hold written-down
knowledge, such as standards, decision records and runbooks. It answers
questions like "what is our rule for retries" with the files and sections
that say so.

It is off by default. Turn it on with its own switch and a source list:

```yaml
semantic:
  docs:
    enabled: true
    sources:
      - repo: acme/standards
        paths: ["."]
      - repo: acme/platform
        paths: [docs/adr/, docs/standards/]
```

It differs from the code index in four ways:

- **Opt-in by switch and source list.** `semantic.docs.enabled: true`
  turns it on, and `semantic.docs.sources` names each repo and the folders
  inside it. Every source lists `paths`; `["."]` takes the whole repo. A
  repo not on the list is never embedded. `enabled: true` with no source is
  a config error, and so is a source with no `paths` or with `"."` beside
  other paths. With `enabled` false
  or unset, sources listed or not, csl never calls the docs model, builds
  and prunes no store, skips the docs pass in `csl sync`, and registers no
  `csl_docs_search` tool; `csl index --docs` and `csl semantic docs` say it
  is disabled. A shared config can carry the source list to a machine that
  keeps the index off. It does not depend on `semantic.enabled`. The
  switch gates the model part only: the source list also scopes the word
  search below, which works with the switch off.
- **Markdown only.** Files ending in `.md` or `.markdown`, never code. The
  same name, size and `.cslignore` rules as the code index apply. The
  long-line data sniff does not, since a paragraph of prose can sit on one
  line. A file reached through a symlink is never embedded, since the link
  can point outside the repo; the build report lists it as skipped.
- **Its own model.** `qwen3-embedding:0.6b` at width 1024 by default, set
  apart from the code model because a measured test ranked prose better
  with it. Each store records the model name as well as the width and the
  chunker version, so a swap between two models of the same width
  re-embeds too.
- **Its own store.** `docs-index/` in the state directory, one file per
  source. Only a repo's main checkout counts, never a linked worktree.

Chunks are markdown sections, cut by the same chunker as the code index (a
heading and its body, up to 6000 characters). The embed requests keep the
8192-token window. Do not raise it: with Ollama 0.31.1, a 32k window
returned all-zero vectors for every input.

Build and refresh:

```sh
ollama pull qwen3-embedding:0.6b
csl index --docs            # build or bring up to date
csl index --docs --status   # each source's store, model and chunk count
```

A build re-embeds only the files whose content changed. It removes the
store of a source that left the list and the files that fell outside a
narrowed path. A source with no checkout is reported and skipped. A
configured path that holds no markdown file gets a warning line, in the
build report and in `csl index --docs --status`: paths match the letter
case exactly, so `Docs/ADR` finds nothing in `docs/adr/`. `csl
sync` and the background refresh run the same pass whenever the docs index
is enabled, and reach Ollama only when a file needs embedding. Switching it
off removes nothing: the stores stay on disk for when it is switched on
again.

The indexer refuses a vector that is all zeros or holds a NaN. That file's
embed fails with an error naming it, and the rest of the build goes on. The
file stays out of the store, its entry from an earlier build included, until
a later build embeds it cleanly. A stored zero vector would score the same
against every query and push wrong files up the ranking. The code index
embeds through the same step and treats a refusal the same way: a warning
line names the file, the rest of the repo is saved, and `csl index
--semantic-all` exits non-zero once every repo is done, as `csl index
--docs` does.

A query embeds the question with the same model and ranks every section of
the configured sources. With the default model the question carries an
instruction written for prose ("Given a web search query, retrieve relevant
passages that answer the query"), not the code index's one; documents are
embedded bare, so the instruction never touches a stored vector. Several hits in one file collapse under it. Files
come back best first, each with its best three sections. A section shows its
heading trail (`Reliability > Retries`), line range, score and opening text. `--repo` (a regex) and `--path` (a folder such as
`docs/adr/`, or one file) narrow it. A store built with another model is left out of
the search, with a note, until the next build.

```sh
csl semantic docs "what is our rule for retries"
csl semantic docs "why did we pick postgres" --path docs/adr/ --json
```

The search runs in the calling process, not the daemon: the stores are
small, and the cost of a query is the embed call.

### Word search over the same sources

`csl search --docs` (and `docs: true` on `csl_search` and on each
`csl_search_multi` query) runs a normal lexical search kept to the files
the docs index holds: the listed repos, the listed paths, markdown only. It
needs the source list and nothing else: no Ollama, no docs store, and
`semantic.docs.enabled` or `semantic.enabled` can be off. A machine that
cannot run the embedding model still gets the vetted list, by word.

```sh
csl search "retention" --docs -o content
```

Both searches take their scope from one rule, so they agree on the files.
A folder holds itself and what is under it, and `docs/adr` does not match
`docs/adr-old/`. `"."` is the whole repo, paths match the letter case
exactly, and a file is markdown by the same extensions. Each source
resolves to one main checkout the same way. A source the lexical index does
not hold is named in a note and the others still answer. Neither follows a
symlink.

The scope is the same, but each search reads from its own index, and the
two indexes do not take every file. So a file inside a source can be in one
search and not in the other:

| File | Word search (`--docs`) | Docs index |
|------|------------------------|------------|
| Markdown that git does not track | found | left out |
| Under a hidden folder other than `.github`, `.claude` and `index.allow_hidden_dirs` | left out | found |
| Under a build or dependency folder (`out`, `build`, `dist`, `target`, `vendor`, `node_modules` and the like) | found | left out |
| Larger than 1 MiB, up to the lexical limit of 2 MiB | found | left out |
| Named like a Dockerfile, such as `Dockerfile.md` | found | left out |

A source path under a hidden folder gets no note: the word search returns
nothing for it. Add the folder's name to `index.allow_hidden_dirs` to have
the lexical index take it.

## See also

- [Architecture](architecture.md): daemon lifecycle and hybrid fusion.
- [Configuration](configuration.md): every `semantic.*` key, including
  `semantic.docs`.
- [CLI reference](cli.md): `csl index`, `csl semantic`, `csl semantic docs`,
  `csl hybrid` flags.
