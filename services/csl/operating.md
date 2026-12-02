# operating csl

csl is local code search: it indexes every git checkout under the configured
directories with zoekt. It answers queries from one binary through three
surfaces: the `csl` CLI, an MCP stdio server (`csl mcp`), and a loopback web
UI (`csl web`). Lexical search always works; semantic and hybrid search are
optional and backed by a local Ollama server.

## how it runs

Nothing has to be running for search to work. Every query path (CLI, MCP
tool, web API) pings the background search server on its Unix socket and, if
nothing answers, forks `csl search --serve` as a detached process. That
server keeps the zoekt shards mmap'd across queries and idle-exits after 10
minutes (`daemon.idle_timeout_minutes`). If it cannot be reached at all, the
caller opens the shards in-process for that one query, so a dead search
server slows queries down but does not fail them.

`csl mcp` is a stdio shim spawned per session by the MCP client. The shim
being up says nothing about the search server; each tool call runs the same
ping-then-fallback path. The only long-lived process is the web UI,
`csl web` (default {{.BaseURL}}), typically supervised by t-man as the
csl-web agent.

MCP tools answer in `text` by default: csl_search prints ripgrep-style
headings with `LINE:match` lines, csl_read prints `LINE:text`, and tools
without a renderer of their own fall back to `key: value` lines. Pass
`response_format` on a call (`json` for the structured object; `jsonl`, `csv`,
`markdown-kv`, `xml`, or `toon`, Token-Oriented Object Notation) or set
`mcp.response_format` in config.yaml. The parameter wins, and an unknown value
in either place is an error that names its source.

`csl outline <repo> [path]` and the csl_outline tool are the one query path
that skips the index. They walk the working tree with the indexer's skip
rules and extract definitions with the tree-sitter grammars. Then they rank
them by how many other files hold the name as a whole identifier. Nothing
has to be indexed or running, and the outline is always current. An outline
that looks thin is usually the scope. Fields, enumerators, and markdown
headings are out unless `kinds` names them (the empty-result line says how
many were skipped), and test files are out unless include_tests is set. Only
languages with a grammar (Go, TypeScript, Python, Java, protobuf, bash,
markdown) contribute definitions, and a `path` narrows the definitions but
never the reference count. A `files_capped` result stopped at max_files
(20000) and covers the first files in path order only. A list the limit cut
(default 100, max 500) is marked truncated with the full symbols_total. Its
next_limit is the limit that returns the rest, up to 500; past that, narrow
with path or kinds.

A linked git worktree (a branch checked out beside its main clone, say
under ~/.worktrees) is not in the main index: that index holds each repo's
main checkout, so a plain search from a worktree answers from the default
branch. Pass `worktree` (a path inside the worktree, or its org/repo@branch
name) on csl_search, csl_search_multi, csl_count, csl_read, csl_outline or
csl_ask, or `--worktree` on the matching CLI command (`--worktree .` for the
one you are in). The call then covers that worktree alone, from an index of
its own, and results name the repo org/repo@branch.

The working directory never narrows a CLI query on its own: a fleet-wide
search run from inside a worktree still covers the fleet. The one exception
is a `--repo` that selects only the worktree's repo (`'thismoon$'`, not
`thismoon` when thismoon-arcade also exists). The CLI then answers from the
worktree and says so on stderr; `--no-worktree` keeps it on the main
index. A call without either never opens a worktree index.

A worktree index is built on first use and rebuilt whole when any file in
the worktree changes, because a working tree has no commit to build a delta
against. The rebuild reads every file again: about 2 s and 40 MB for a
mid-size repo, more for a large one. An edit loop pays it on the first
search after each edit. A rebuild writes a new copy beside the one searches
read and switches over once it is complete, so a search never sees a
half-built index. When another call is mid-rebuild, a search answers from
the previous build, and its result carries a note saying so. With no
previous build it waits up to 2 minutes, then fails naming the build. At
most 16 worktree indexes stay on disk: past that, the least recently used
goes, never one in use.

## asking over many files

csl_ask (and `csl ask` on the CLI) answers a question over the files 1 to 10
zoekt queries select. Pick it over csl_read or a whole-file Read when a file
runs to 300 lines or more, or the question spans several files, and only the
answer is needed. A named file or directory is a query such as
`f:^path/to/file\.go$` or `f:^path/to/dir/`, and a capped csl_read ends
with the csl_ask call for its file, ready to copy. It runs the queries the
way csl_search_multi does and collects the matching files whole, in rank
order. A cheap hosted worker model reads them, Haiku at low effort by
default (`ask.model`, `ask.effort`). Only the answer and a footer line come
back, so the files never enter the caller's context. Each question is one
model call, and the footer gives its list price. The corpus stops at
max_files (default 20, max 100) and max_lines (default 6000, max 20000). A
file that can't go in is listed under corpus.skipped in the JSON form, and
the next file takes its place. corpus.truncated, or `truncated` in the
footer, means matching files were never read. A query relaxed the way
csl_search relaxes one keeps its files and is named under relaxed and in the
footer.

The worker is picked the way kit/llm picks one, unless `ask.backend` forces
it. A LiteLLM proxy comes first when LITELLM_BASE_URL is set (with
LITELLM_API_KEY when the proxy wants one). Next is the claude CLI when
`claude` is on PATH, which needs no variable and answers on whatever account
it is signed into. OpenRouter comes last when OPENROUTER_API_KEY is set. An
MCP host passes no login-shell environment, so the csl recipe ships
`csl-env.sh`, a launcher that pulls exactly those variables from the secrets
file and execs csl. The `ask-backend` doctor check names the worker that
resolves.

Failure modes, none of which spends a model call:

- No backend: the call fails naming what to set (LITELLM_BASE_URL, claude
  on PATH, or OPENROUTER_API_KEY). In `csl doctor`, ask-backend reports ok
  with that note, since search works without a worker. Only an unknown
  `ask.backend` or `ask.effort` value fails the check.
- Zero files: no query matched, and the error carries each query's
  zero-result hint, the same diagnosis csl_search gives. Fix the query.
- Corpus over the caps: a file that does not fit is skipped, not cut, and
  the rest still go. When no matching file could go in (one file over
  max_lines, say), the call fails naming the files and why. Raise
  max_lines, narrow the queries, or read the region with csl_read.

## where state lives

`config.yaml` sits in the config directory (`--config`, else CSL_CONFIG, else
~/.config/csl); `csl config` prints the path it resolved and the settings in
effect. The file is optional: with none, csl runs on defaults with no repos
configured and every surface says which file to create. A file that exists but
does not parse is an error. Everything csl writes sits under {{.StorePath}}:

- `search-index/`: the lexical index. `state.json` records each repo's
  fingerprint; `<hash>.zoekt` shard files sit beside it. `.csl-sync.flock`
  is the sync lock every index writer takes, a file lock; the file holds
  the holder's PID and is never deleted. Its holder also writes
  `.csl-sync.lock`, the lock file of csl versions from before the file lock.
- `worktree-index/`: one throwaway lexical index per linked worktree a call
  named, in `<dir-name>-<hash>/`: each build in its own `g-<random>/`
  directory, and a `current` file naming the one searches read. It is
  removed once its worktree is gone,
  or when it is the least recently used past the cap: on the next worktree
  call, or by the next full `csl sync` or web refresh.
- `semantic-index/`: per-repo vector stores, present only after a
  `csl index --semantic-all` run.
- `docs-index/`: one vector store per docs source, present only when
  `semantic.docs.enabled` is true, `semantic.docs.sources` lists sources,
  and `csl index --docs` or a sync has run. Switching the docs index off
  leaves it in place. `docs-index/model-file.json` caches the model file's
  hash when `semantic.docs.model_sha256` is set; deleting it, or a folder
  csl cannot write it to, only makes the next check hash again.
- `search-daemon.sock` / `.pid` / `.log`: the search server's socket, PID
  file, and rotated log.
- `reindex.queue`: repo paths queued for reindex, drained by `csl sync`.

## failure modes

Start with `csl doctor` (or the csl_doctor tool, same checks as JSON): one
ok/FAIL line per check. The checks are config, repos discovered, state file,
index freshness, shard integrity, search-server responsiveness, the
csl_ask worker (ask-backend) and the docs model pin (docs-model-pin), plus
two web-only checks (web-ui-reachable,
web-ui-version-skew) that can fail while search keeps working. The config
check fails on a file that does not parse, or one that parses and sets no
`dirs`, the usual cause of "csl finds nothing at all". repos-discovered
fails when a loaded config discovers nothing and, when a filter dropped
everything, says so with a count per filter. No config file at all is not a
failure: the check reports ok with the path to create beside it. `--repair`
resets a corrupt state file; the tool never repairs.

Empty search result: usually the query, not an error. zoekt AND requires all
space-separated terms in the SAME file, so 3+ terms almost always return
zero. Use 1-2 terms plus repo:/f:/lang: filters. OR is `|` with no spaces
(`a | b` is three AND terms; uppercase OR is a literal). `f:` takes a regex,
not a glob (`f:\.go$`). csl_search and `csl search` share the empty-result
path: the zero_result_hint counts files per AND term (term_counts), and the
search reruns once without the terms that match nothing, reporting
relaxed_query and dropped_terms. `csl search` prints both on stderr, or as
fields with --json. A query of only quotes or with an unbalanced quote is
refused with the fix. Run `csl query
"<pattern>"` (or csl_query_validate) to see how the query parsed and the
term split. If the query is fine, the repo may not be indexed:
`csl repo <name> --list` resolves it. An empty result means the repo is not
checked out, not under the configured dirs, or dropped by index.hosts or the
exclude list (`csl repo --list --skipped` says which, and why).

Stale index: a repo's fingerprint (HEAD, branch, dirty state) no longer
matches `state.json`. Searches answer from the old shards and do not
rebuild them: `csl index` (stale repos only), `csl sync` (pull + reindex),
a drain of `reindex.queue` or the `csl web` refresh does. `csl index
--status` and csl_index_info show staleness counts.

Repo never indexed: `state.json` has no entry for it. `csl search` and
`csl count` build it before they answer. While another writer holds the
sync lock they run no git and build nothing, and stderr says how many
repos they go on without. csl_search, csl_search_multi, csl_count and the web
search (hybrid mode too) never build: they answer without it and name it
in `note`. `csl index`, `csl sync` or the web refresh builds it. A new
clone can take 5 seconds to show up in the MCP search tools, which share
one walk of the dirs for that long.

Index lock held: `csl sync` or `csl index` fails with "another sync is
running: held by PID N". Those two wait up to 2 seconds for the lock first.
A holder past that is a sync, a web refresh or another index run: let it
finish, or look at it with `ps -p N`. The kernel frees the lock when its
holder exits, so a crashed or killed csl never leaves it held. The query
surfaces never wait: csl_repo_reindex fails naming the PID, and searches
answer without what they would have built.

Older lock file: "the older lock file ... names csl process PID N" means
`.csl-sync.lock`, the lock file of csl versions from before the file lock,
names a live csl. Either an older csl, still running since an upgrade,
holds it, or the file was left behind and a csl now runs under its PID.
Look with `ps -p N`: if that process is not indexing, remove the file. If
it is an older csl that is indexing, removing the file lets a second writer
in, so restart it instead (`csl web`, or the agent session running an old
`csl mcp`).

Two gaps stay while an older csl runs. It can read the file in the instant
between its creation and the PID written into it, take it as stale and
write beside a newer csl. And deleting both lock files while a writer holds
the lock, by hand or by an older csl's `csl index --clean`, lets a second
writer in.

No file locks: "refuses file locks" means the state directory sits on a
filesystem without file locks, as some network and FUSE mounts are. No
index write runs there: move the state directory to a local disk
(`XDG_STATE_HOME`).

Slow or hung git: a git that reads a repo's state (HEAD, branch, `git
status`) is killed after 5 minutes, the bound a pull has too, in the pull
phase of a sync as well as in the index phase. So a hung git never holds
the index lock for good. A repo whose state git cannot read before a pull
is reported as failed and not pulled. `csl sync`, `csl index` and the `csl
web` refresh then leave that repo as it was: no build, no record, and its
old shards still searched. Each prints one warning line naming the repo
and the bound; the refresh writes it to its log. The repo is not
remembered as refused and is tried again on the next run. `csl index --status` shows it as `timed-out`,
and csl_repo_info and csl_repo_health give `action: error`.

Repo with no commits (a fresh `git init`): git cannot fingerprint it, so
no build can record it, and csl does not count it as missing. No note
names it; a zero-result hint narrowed to it says it has no commit yet.
`csl search` and `csl count` run no git and take no lock for it. `csl
index` writes its shards on every run but records nothing, and `csl index
--status` shows it as `no-commits`. Its first commit makes it missing like
a fresh clone: the next `csl search`, `csl count`, `csl index` or `csl
sync` builds and records it.

Repo git refuses (a clone another user owns, which git calls dubious
ownership; a reftable repo with staged files and no commit, whose stored
objects read as a commit): no build can record it either. The first `csl
search`, `csl count`, `csl index` or `csl sync` that meets it remembers
the refusal in `state.json` (`refused`) with git's first line and the
state of its HEAD files; a search or count that does prints one line
naming the repo, git's reason and `csl index`. From then on no note names
it, `csl search` and `csl count` run no git, take no lock and print
nothing for it, and a zero-result hint narrowed to it gives git's reason
and `csl index`. A commit, checkout or pull moves its HEAD files and makes
it missing again, so a reftable repo's first commit is picked up by the
next search. A fix that moves no HEAD file, such as `chown` or a
`safe.directory` entry, is seen only by `csl index` or `csl sync` (and so
the web refresh), which try every such repo on every run and record it
once git reads it, dropping the refusal. `csl index --status` shows it as
`git-refused` with git's reason, or `missing` once git reads it. A csl
older than this record drops it on its next save, and the next call meets
the repo afresh.

Semantic or hybrid unavailable: `available=false` (hybrid degrades to
lexical-only) until `csl index --semantic-all` has run once and Ollama is up
with the configured embedding model pulled. `csl config` shows the model in
effect. The csl_semantic_search and csl_hybrid_search tools are registered
only when `semantic.enabled` is true, so a client that lists neither is
looking at a machine with semantic search turned off.

Docs search unavailable: the docs index is off by default.
csl_docs_search is registered only when `semantic.docs.enabled` is true
and `semantic.docs.sources` lists a source; while it is off, `csl semantic
docs` and `csl index --docs` print one line saying it is disabled, and
`csl index --docs --status` and csl_index_info report it disabled with the
configured sources. Enabled, `available=false` means no store is built
with the configured docs model: run `csl index --docs` with Ollama up
and that model pulled (`qwen3-embedding:0.6b` by default). `csl index
--docs --status` shows each source's store and model. A source reported as
skipped has no main checkout under `dirs`, or more than one. A warning
that a path holds no markdown file usually means the path in
`semantic.docs.sources` differs from the folder's name, letter case
included. A file named as skipped is reached through a symlink, which the
docs index never follows.

Docs search note "N file(s) changed since the build: run csl index
--docs": the search found tracked markdown changed, added or removed since
the last build that the store still lacks. A search embeds up to 5 changed
files of 48 KB together itself before it answers, about 3 s at most. More
than that, one file over 48 KB, or Ollama not ready, leaves those files to
the build; a removed file is still dropped. With the sync lock held by
`csl sync`, the web refresh or a `csl index` run, the search answers from
what it embedded and does not save it. A file the model refused counts too, and a search does not send it
again until its text changes. `csl index --docs` brings the files in and
names any the model refuses, and so does the next sync. `csl index --docs --status` (CHANGED)
and csl_index_info (`docs.changed`) show the count per source.

Docs model pin refused: an error starting `docs model pin:` means
`semantic.docs.model_sha256` is set and the file Ollama loads for the docs
model is not that file, or the check could not tell. Run `csl doctor`; its
docs-model-pin line names the cause. "Ollama serves ... from file sha256 X,
the pin is Y" means the model name loads another file (a moved tag, another
pull): load the pinned file again (`docs/semantic.md`, "Pinning the model
file"). "file ... hashes to" means the bytes on disk changed. "a pin needs
Ollama on this machine" means `semantic.ollama_url` names another host, or
the file Ollama names is unreadable here. "loads more than one weight file",
"holds 2 model layers" or "holds a ... layer" means the model loads more
than the pinned file (a shard, an adapter, a projector), which a pin does
not cover. "is an Ollama cloud model" means the name runs on a remote host.
A message ending "the Ollama version may be newer than csl knows" means csl
cannot read Ollama's manifest layout; update csl, or clear the pin.
Until the check passes, every docs embed is refused: `csl index --docs`
exits 1, sync skips the docs pass, and docs search fails, or names the
stores left out when the pin itself changed since they were built. `csl
index --docs --status` shows the pin, the hash seen and the verdict.

Docs by word, with no model: `csl search '<words>' --docs` (docs on
csl_search and on each csl_search_multi query) searches the same sources
lexically and needs only `semantic.docs.sources`, so it answers while the
docs index is off or Ollama is down. `csl count '<words>' --docs` (docs on
csl_count) counts in the same files, with the same refusals and notes. No
source listed fails with the config path to edit. A `docs:` line on stderr,
or the note in the tool result, names a source left out (no main checkout,
more than one, or dropped by a config filter); the other sources still
answer. It refuses a worktree, since the sources are main checkouts. The
two searches can differ on a file, since each reads its own index. A
markdown file found here and not in the docs index is untracked, over
1 MiB, or under a build folder such as `out`. A source under a hidden
folder gives nothing here until its name is in `index.allow_hidden_dirs`.
`docs/semantic.md` has the full list.

Web UI unreachable: t-man typically supervises it. Run `t-man list` to see
whether the csl-web agent exists, then `t-man restart csl-web`. For a quick
test without t-man, `csl web` in a spare terminal also works.

No owner/system on a repo, or --owner/--system finds nothing: check `csl
doctor` (catalog-descriptors) and `csl repo --json <name>`. The descriptor
(catalog-info.yaml or service-info.yaml) must sit at the repo root, or a root
.csl-catalog.yaml must point at it.

## version skew

`csl version -o json` reports the binary on PATH; `GET {{.BaseURL}}/version`
reports the running web process. `csl doctor` runs the comparison as its
web-ui-version-skew check. When the `commit` values differ, an old
process survived an upgrade: `t-man restart csl-web`. Skew that survives a
restart means the plist names a versioned path (a mise install dir); re-add
the agent with the mise shim path. The background search
server can also be an old build; `csl search --stop` kills it, and the next
query forks a fresh one from the current binary.

## first moves

1. `csl doctor` (config, state, freshness, shards, search server, ask
   worker, docs model pin, web UI)
2. Zero results: `csl query "<pattern>"` to see the parse, then retry with
   1-2 terms and filters
3. `csl repo <name> --list` to confirm the repo is discovered at all
4. Compare `csl version -o json` with `GET {{.BaseURL}}/version` for skew
5. Tail {{.LogPath}} if queries keep falling back to in-process search
