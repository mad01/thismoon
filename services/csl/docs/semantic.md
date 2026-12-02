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
  with it. Each store records the model name as well as the width, the
  chunker version and the model pin (see [Pinning the model
  file](#pinning-the-model-file)), so a swap between two models of the same
  width re-embeds too.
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
csl index --docs --status   # the model file check, each store's pin, model, chunk count and changed files
```

A build re-embeds only the files whose content changed. It removes the
store of a source that left the list and the files that fell outside a
narrowed path. A source with no checkout is reported and skipped. A
configured path that holds no markdown file gets a warning line, in the
build report and in `csl index --docs --status`: paths match the letter
case exactly, so `Docs/ADR` finds nothing in `docs/adr/`. `csl
sync` and the background refresh run the same pass whenever the docs index
is enabled, and reach Ollama only when a file needs embedding, or, with a
model pin set, once per pass to check the model file. Switching it
off removes nothing: the stores stay on disk for when it is switched on
again.

The indexer refuses a vector that is all zeros or holds a NaN. That file's
embed fails with an error naming it, and the rest of the build goes on. The
file stays out of the store, its entry from an earlier build included, until
a later build embeds it cleanly. The docs index records the refused text's
hash, so a docs search does not send it again. A stored zero vector would score the same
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

### How a search stays fresh

A docs search checks its stores against the checkouts before it ranks. For
each source it searches, it lists the tracked markdown and hashes each
file, the rule a build uses, with no model call. That takes 13 ms for 389
notes (3 MB) and 24 ms for 413 notes in a large repo. When files changed,
were added or were removed since the build, the search embeds the changed
files with no lock held. Then it takes the sync lock that `csl index
--docs` and `csl sync` hold, merges into the store, saves it and answers
from it.

Under the lock it reads the store file again every time, in case another
writer saved it meanwhile, and holds the lock about 50 ms for a store of
389 notes. It checks the files it can return, so a search with
`--path docs/adr/` embeds the changed files under `docs/adr/` only. A file
removed outside `docs/adr/` stays in the store. An untracked file stays
out, as in a build.

A search embeds at most 5 files, and at most 48 KB of them together. A
median note (about 6 KB, 8 sections) embeds in about 0.4 s with the default
model on a warm local Ollama, a large one (about 17 KB) takes about 0.9 s,
and a 47 KB one about 3 s. So five median notes add about 2 s, and the size
bound keeps the wait near 3 s at most. Dropping a removed file needs no
model and counts against neither bound. With a model pin set, the search checks the model file
the way a build does before the first embed, hashing it afresh, since the
vectors it saves stay in the store as a build's do. For the default model
(640 MB) that adds about 0.25 s when the file is in memory, more when it is
read from disk.

The search adds one note with the count and the command, such as `3
file(s) changed since the build: run csl index --docs`, for the files the
store still lacks after it. It embeds none of the changed files, and
answers from the store as it is, when:

- more than 5 files changed, such as after a pull;
- the changed files hold more than 48 KB together, such as one very large
  note;
- Ollama or the model is not ready for the build's check;
- an embed fails partway.

It still drops the removed files then, under the same lock, so the note
counts only the changed files. When another index writer holds the sync
lock (`csl sync`, the background refresh in `csl web`, a `csl index` run),
the search answers from what it embedded and dropped without saving it,
with the same note. None of these fails the search, and a store is saved
whole or not at all. Another writer may save the store between the
search's check and its merge. A file whose entry that writer changed then
stays as the writer saved it, and counts in the note, unless the writer
stored the very text the search embedded.

A file the model refuses stays out and counts in the note, as in a build.
The store records the refused text's hash, so later searches do not send it
again until the text changes; the next build tries it again. Two searches
at once in one process take turns: the second waits for the first, then
finds the files already embedded. Two processes can embed the same file at
once, which costs model time only.

A search never turns into a full build, so some changes still need `csl
index --docs`. They are a source with no store yet, a store built with
another model, width, pin or chunker, a source added to or dropped from the
list, and more changed text than one search embeds. `csl sync` runs that build
too, and so does the background refresh in `csl web`, every 15 minutes by
default. `csl index --docs --status` and `csl_index_info` count the changed
files per built source with the same check.

### Pinning the model file

A model name in Ollama is a label, and the file behind it can change: a tag
moved upstream, another quantisation pulled under the same name, a typo in
`embed_model`. Ollama never checks a file again once it is on disk, so its
name for the file is only a claim. The pin makes csl check the bytes. Set
`semantic.docs.model_sha256` to the SHA-256 of the file. Before every docs
embed request, csl then asks Ollama which file the name loads (`POST
/api/show`) and hashes that file itself. It sends nothing unless the hash
is the pin. With no pin, csl behaves as before.

csl publishes the file it was tested with as a release of this repo,
tag `models/qwen3-embedding-0.6b-q8_0/v1`. The file is
`Qwen3-Embedding-0.6B-Q8_0.gguf` (639,150,592 bytes), with `SHA256SUMS`,
`LICENSE` and `SOURCE.md` beside it. Its SHA-256 is:

```
06507c7b42688469c4e7298b0a1e16deff06caf291cf0a5b278c308249c3e439
```

To load it and pin it:

1. Download the four release files into one folder, then check them:
   `shasum -a 256 -c SHA256SUMS`.
2. Write a `Modelfile` beside them holding one line,
   `FROM /absolute/path/to/Qwen3-Embedding-0.6B-Q8_0.gguf`, and load it under
   the default name: `ollama create qwen3-embedding:0.6b -f Modelfile`.
3. Set the pin and check it:

   ```yaml
   semantic:
     docs:
       model_sha256: 06507c7b42688469c4e7298b0a1e16deff06caf291cf0a5b278c308249c3e439
   ```

   Then run `csl doctor`; its `docs-model-pin` line names the hash it
   computed. `csl index --docs` re-embeds every store once, since a store
   records the pin it was built under.

There is no download command; the steps above are the whole path, and
`csl doctor` stands in for a second `shasum`.

How the check works:

- It reads the `FROM` line Ollama prints for the model and requires it to
  be the first command, naming an absolute path whose file name is
  `sha256-<hex>`. A second `FROM`, an `ADAPTER` or a `DRAFT` line anywhere
  after it is refused, since csl would hash only one of the files Ollama
  loads. Template, system and license text comes after the first command, so
  it cannot stand in for it.
- A name whose digest differs from the pin fails at once, with no file read.
  Otherwise csl resolves any symlink on the way to the file, requires a
  regular file, and hashes it (about one second for this file). It refuses
  a file that changes while it is read.
- The `FROM` line names only the first model layer of the model's manifest.
  Ollama 0.40.19 loads any further model layer as a shard of the first and
  prints nothing for it. So once the hash matches, csl reads the manifests
  Ollama could resolve for the name, in the models folder that holds the
  file: Ollama names every file `<models>/blobs/sha256-<hex>`, so a custom
  `OLLAMA_MODELS`, or another `HOME` for csl, changes nothing. csl reads both
  layouts, `manifests-v2/` and `manifests/`, under both spellings of
  Ollama's registry host and every stored name that differs only in letter
  case, plus each entry of a manifest list whose manifest is on disk. Each
  must list the pinned file as its one model layer, beside text and settings
  layers only. A second model layer, another model layer in place of the
  pinned file, or a projector, adapter, draft or tensor layer is a
  mismatch. csl read the manifest and found weights it does not cover.
- What csl cannot place is refused as `unchecked`, never passed: no manifest
  found, one that does not parse, one with no model layer, a manifest or
  layer type csl does not know, a model file outside a `blobs` folder, or an
  entry in the models folder other than `blobs`, `manifests`, `manifests-v2`
  and `metadata`. Dot entries such as `.DS_Store` are ignored. So is a
  `lost+found` folder, which a Linux file system keeps at its root when
  `OLLAMA_MODELS` is the root of its own disk. A `lost+found` that is a file
  or a link is refused, since the file system only makes the folder. Most
  of these messages end "the Ollama version may be newer than csl knows". An
  Ollama upgrade that changes the layout stops docs embedding on a pinned
  machine until csl learns the new layout; it never lets an unchecked file
  through.
- A cloud model is refused. A name with a `:cloud` or `-cloud` suffix is
  refused before Ollama is asked, since Ollama sends both `/api/show` and
  `/api/embed` for it to its cloud. So is a model whose `/api/show` answer
  carries `remote_host` or `remote_model`. A name that is a blob digest is
  refused too, since csl cannot read its manifest.
- A name that ends in a colon, such as `acme:`, is refused. Ollama 0.40.19
  does not read it as `acme:latest`: it marks the empty tag as missing and
  rejects the whole name, so `/api/show` and `/api/embed` fail for it too.
  csl refuses it the same way instead of guessing a tag.
- The hash is cached in `docs-index/model-file.json` with the file's path,
  size and modification time. Each embed request checks the name and the
  manifests and uses the cache while those three stay the same; every `csl
  index --docs` run, every sync pass, every search that embeds a changed
  file and every `csl doctor` hashes the file again, a search before it
  takes the sync lock. The cache is best-effort: when it cannot be written, the check
  still passes or fails on the hash it just computed, and the next check
  hashes again.
- A pin needs Ollama on the same machine, since csl reads the file Ollama
  reads. With `semantic.ollama_url` on another host, a pin refuses every
  embed.
- A store built before the pin, or under another one, is left out of search
  with the usual note until `csl index --docs` rebuilds it. A search over
  such stores alone embeds nothing, so it never reaches the check.

With a pin set, `csl index --docs` and each sync pass run the check once at
the start, whether or not a file needs embedding. When it fails, `csl index
--docs` exits 1 before it touches any store, and `csl sync` prints `docs:
skipped (...)` and goes on. A search over stores built under the current
pin fails before the question is embedded: `csl semantic docs` exits 1 and
`csl_docs_search` returns a tool error. Each message starts `docs model
pin:` and says what differed. `csl index --docs --status` shows the pin,
the hash seen and the verdict, and `csl doctor` fails `docs-model-pin`. The
verdict is `mismatch` when csl found another file or other weights, and
`unchecked` when it could not decide; both refuse every embed. The
status check uses the cache and waits 2 seconds, so a file not hashed yet
can show `unchecked` with a note to run `csl doctor` or `csl index --docs`,
which hash it.

The pin does not cover three cases. A hostile or replaced Ollama can answer
`/api/show` with any path. Another process running as the same user can
change the file or a manifest between the check and the embed. A loopback
`ollama_url` whose port forwards to another machine, such as an SSH tunnel,
is outside what the check can see: csl reads the files on this machine
while the embeds run elsewhere. The hash
proves the file is the published one; it says nothing about whether the
model is safe.

### Word search over the same sources

`csl search --docs` (and `docs: true` on `csl_search` and on each
`csl_search_multi` query) runs a normal lexical search kept to the files
the docs index holds: the listed repos, the listed paths, markdown only.
`csl count --docs` (`docs: true` on `csl_count`) counts in the same files.
Both need the source list and nothing else: no Ollama, no docs store, and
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
