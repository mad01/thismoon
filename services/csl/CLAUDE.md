# csl, local code search daemon and MCP server backed by zoekt

Indexes local git repos and exposes them over a stdio MCP interface, a CLI,
and a localhost web UI. Imported from `github.com/mad01/code-search-local`;
the name is the source repo's initialism.

## Module layout

```
cmd/csl/           entrypoint
engine/            the one public package: lexical index, search, count and
                    read over the repos and index dir the caller names, for
                    other Go modules to import
internal/
  cli/             Cobra commands (web, mcp, search, count, query, read,
                    ask, repo, index, semantic, hybrid, sync, hooks, doctor,
                    config, version)
  ask/             the bulk reader behind csl_ask / `csl ask`: the worker's
                    system prompt and line-numbered message format (the eval
                    imports both), the corpus caps and builder, the kit/llm
                    worker call, and the list-price table
  cslignore/       loads a repo's .cslignore file into compiled glob patterns,
                    shared by the lexical and semantic indexers
  daemon/          search daemon lifecycle (socket, pid, log)
    proto/         gRPC service definition + generated code for the daemon
                    RPC (search.proto, search.pb.go, search_grpc.pb.go)
  search/          zoekt indexer/searcher wrappers
  gitcmd/          the one way csl runs git in a checkout: command-line
                    overrides that keep the checkout's own config from
                    starting a program (see Gotchas)
    gitcmdtest/    the sealed git, the planted checkout and the clone one
                    commit behind its origin that the git call-site tests
                    share
  grammar/         the one table of tree-sitter grammars and the path-to-language
                    rule, shared by symbols/ and semantic/
  symbols/         tree-sitter symbol extraction feeding zoekt's symbol
                    sections (sym: queries, definition-first ranking)
  outline/         the repo outline behind `csl outline` / csl_outline:
                    definitions from symbols/ ranked by cross-file reference
                    count, read straight from the working tree
  linerange/       the one line-range reader, shared by `csl read`, csl_read
                    and engine/
  semantic/        text embedding + code chunking for vector search, and the
                    docs index (docs.go, docs_search.go, and the search's
                    own refresh in docs_refresh.go): markdown of the
                    configured docs sources, its own model and store, and
                    the docs model pin (modelpin.go, and the manifest
                    check in modelpin_manifest.go)
    pintest/       the Ollama stand-in the pin and docs search tests share:
                    /api/show naming a small temp blob in a temp models
                    folder with its manifest, request counts, the texts it
                    embedded, and keyword vectors (SetVectors, Keywords)
  docscope/        the one rule for which files the docs sources cover
                    (source resolution, path match, markdown), and its
                    zoekt translation; the docs index and `csl search
                    --docs` both use it, so neither imports the other
  zoektquery/      the one quoting of a plain string inside a zoekt query,
                    shared by docscope/ and engine/
  hybrid/          Reciprocal Rank Fusion of lexical + semantic results
  lexical/         the rules `csl search` and csl_search share around a zoekt
                    query: shape check, case-insensitive repo filter, the
                    docs scope (DocsScope), and on zero hits the per-term
                    counts, the relaxed rerun and the zero-result hint
    lexicaltest/   the fixture index the lexical, cli and mcpserver tests
                    share, and the docs fixture the docs scope tests share
  worktree/        a linked git worktree's own lexical index: resolving a
                    worktree argument (path or org/repo@branch name), the
                    CLI's --repo rule (SelectsOnly), and Ensure, which
                    leases the index and, when it is out of date, builds
                    a new generation of it under the build lock
    worktreetest/  the clone-plus-worktree fixture the worktree, mcpserver
                    and cli tests share
  queue/           reindex queue drained by `csl sync` / `csl index --drain`
  syncer/          the sync engine (pull all + reindex changed) shared by
                    `csl sync` and the background refresh, incl. the sync lock
  indexbuild/      the repos a query's scope holds that the index never held:
                    the scope, the missing rule and note, and the foreground
                    build of `csl search` and `csl count`
    indexbuildtest/ the three-repo fleet fixture (acme/alpha, beta, gamma) the
                    indexbuild, cli, mcpserver and web tests share
  refresh/         background refresh loop + status inside `csl web`
  repo/            repo discovery + host routing
    config/        config.yaml loading + path resolution (--config, CSL_CONFIG,
                    XDG config dir)
      configtest/  the config isolation the cli, mcpserver and selfcheck
                    tests share: a temp home with both path overrides cleared
    finder/        concurrent filesystem walk + remote URL parsing + HEAD check
    catalogspec/   reads the catalog descriptor a repo may carry at its root
                    (catalog-info.yaml, service-info.yaml, or a
                    .csl-catalog.yaml pointer)
  picker/          csl's own fuzzy-finder picker (tcell), used by `csl repo`
  mcpserver/       MCP stdio server wiring (csl_* tools)
  selfcheck/       the doctor check list, shared by `csl doctor` and the
                    csl_doctor MCP tool (internal/cli already imports
                    mcpserver, so the checks cannot live there)
  web/             HTTP shell + embedded frontend (assets/index.html,
                    assets/static/app.js, app.css)
Makefile
```

Part of the thismoon single Go module. There is no go.mod here: packages live
under `github.com/mad01/thismoon/services/csl/...`.

`engine/` is public API (docs/adr/0064). Its exported signatures are
additive-only, and no `internal/` or zoekt type appears in one.
`engine/deps_test.go` fails when it pulls in the daemon, semantic search,
`internal/lexical` or a shell.

## How it works

The CLI, `csl mcp`, `csl web`, and the search daemon are all thin shells over
the same internal packages (`internal/search`, `internal/repo/finder`,
`internal/daemon`); no logic is duplicated between them.

**The daemon serves queries when it's running, with an in-process fallback.**
Every query path (CLI `search`/`count`, MCP tool call, web API request) calls
`daemon.EnsureDaemon()`, which pings the daemon's Unix socket and, if nothing
answers, forks `csl search --serve` as a detached background process
(`daemon.StartBackground()`). The daemon opens the zoekt shards once and
keeps them mmap'd across calls, so repeat queries in a session are fast. If
the daemon is unreachable or the RPC fails, the caller opens shards
in-process for that one query instead. The daemon idle-exits after 10
minutes by default (`daemon.idle_timeout_minutes` in config), or on
`SIGINT`/`SIGTERM`/`csl search --stop`.

**Index freshness.** Each repo's fingerprint is
`sha256(HEAD + "\n" + branch + "\n" + git status --porcelain + "\n" + index format version)`,
compared against the one stored in `state.json`. A mismatch marks the repo
stale. The format version (`indexFormatVersion` in `internal/search/index.go`)
bumps whenever a shard's contents change for an unchanged tree (adding symbol
sections, say), so every repo re-indexes once after such an upgrade.
A query does not refresh a stale repo. What does: `csl sync`, `csl index`,
a drain of `reindex.queue` (`csl index --drain`, or the sync that drains
it), and the `csl web` refresher. The daemon path checks nothing. Only the
in-process fallback of `csl search` starts a rebuild of the stale repos
after it answers (`reindexInBackground`). That rebuild runs in the CLI's
own process, which usually exits first, so it is not a refresh to rely on.
The daemon gets no such refresh by design.

A repo in a query's scope that `state.json` has no entry for and that has
a commit is missing (`indexbuild.Missing` over `indexbuild.Absence`: a map
lookup per repo, and for a repo with no entry a few reads of its git files,
`finder.ReadHead`; no git). Two kinds are never missing, since no build
could record them and a note naming them would never clear. A repo with no
commits (a fresh `git init`): git cannot fingerprint it, and its first
commit makes it missing like a fresh clone. A repo git refused to
fingerprint (a clone another user owns, which git calls dubious ownership,
or a reftable repo with staged files and no commit, which `ReadHead`
counts as having one because it reads the object store there): the first
build or `csl index` or `csl sync` that meets it remembers the refusal in
`state.json` under `refused`, keyed like `repos`, with git's first stderr
line and the signal of its HEAD files (`finder.Head.Signal`: HEAD, the ref
it names and that ref's value, or the reftable table lists). It stays out
of Missing while that signal holds, so a call pays no lock and no git for
it; a commit, checkout or pull moves the signal and makes it missing again.
A fix git sees without a HEAD file moving, such as a changed owner, is
cleared by `csl index` or `csl sync`, which try every such repo on every
run; recording a repo (`IndexState.SetRepo`) drops its refusal, and a full
sync's prune drops the refusal of a repo discovery no longer returns. An
older csl ignores the `refused` key and drops it on its next save; the
repos are then met afresh, once. `internal/indexbuild` is the one place for
the scope, that rule, the note and the foreground build; the zero-result
hint counts unindexed repos by the same rule, and gives a repo with no
commits and a refused repo a note of their own. A scope narrowed by
`--repo` or `--docs` covers its own repos only.
- `csl search` and `csl count` build the missing repos in the foreground
  before they answer (`planIndex` and `buildMissing` in
  `internal/cli/search.go`, `indexbuild.Builder.Build`). The build takes the
  sync lock before any git, so a held lock costs no git. The call then
  answers from what exists and says in one line how many repos wait. Under the lock
  it reloads the state and builds only what is still unrecorded, so two
  calls at once never build a repo twice. Every repo is fingerprinted (8
  at a time) before the first build, after a "Checking N repo(s) not
  indexed yet..." line when there are more than 8, and one git cannot
  fingerprint is skipped and left out of the "Indexing N repo(s)" count,
  as `csl sync` skips it. One git refused is remembered before the build
  (`indexbuild.Remember`), and the call that remembers it first prints one
  line naming it, git's reason and `csl index`; later calls say nothing.
  Built repos are recorded in batches (`indexbuild.Record`, which
  merges only those entries): every 50 repos or every second, and when the
  build ends or panics, so an interrupted first build keeps every batch it
  saved. A repo whose build fails stays unrecorded with one line naming
  `csl index`. When they built any they answer in-process, since the daemon
  loads new shards only once its directory watcher sees them.
- csl_search, csl_search_multi, csl_count, the web search and the web
  hybrid search never build: they run no git and take no lock for this. The
  answer's `note` names the missing repos (count, up to three names) and
  `csl index`. A long-lived process that built would hold the sync lock
  across calls and lose its work when its session ends. When a zero-result
  hint already names a repo as not indexed, the note leaves it out.
  csl_ask and csl_hybrid_search say nothing about missing repos.
- What builds missing repos otherwise: `csl index`, `csl sync` and the
  `csl web` refresh, whose sync pass indexes every repo with no
  `state.json` entry (`reposToIndex` in `internal/syncer/syncer.go`, and
  `checkRepos` in `internal/syncer/reindex.go`). `csl index` also writes
  the shards of a repo with no commits or one git refuses on every run,
  since `CheckStaleness` counts a repo it cannot fingerprint as stale, but
  records nothing; it remembers the refusals (`StalenessResult.Refused`)
  and names each refused repo on stderr. `csl index --status` shows them
  as `no-commits` and `git-refused`, the latter with git's reason on the
  line below (`reason` in `--json`); its own fresh fingerprints win, so a
  repo git reads now shows as `missing` whatever `state.json` remembers. A
  repo whose git ran past `search.GitTimeout` during the check shows as
  `timed-out`, never `fresh`, with the bound on the line below.
`csl sync` and the `csl web` refresh, which share one engine, reindex every
fingerprint-stale repo whatever its pull status, so an index-format bump heals
on the next cycle.

**Linked worktrees get an index of their own.** The main index holds what
discovery walks to under `dirs`. The walk stops at a repo's root, so a
linked worktree under `~/.worktrees` or a repo's `.claude/worktrees` is not
in it, and a fleet search returns one entry per repo. A call that names a
worktree runs against that worktree alone: `worktree` on csl_search,
csl_search_multi, csl_count, csl_read, csl_outline and csl_ask, or
`--worktree` on the CLI (a relative path such as `.` resolves against the
working directory). The working directory never narrows a CLI query on its
own: agents work in worktrees, and the fleet recipes (`csl search ... |
cut -d/ -f1-2 | sort -u`, `count --group-by repo`, `ask --per-repo`) must
cover the fleet from there. The one implicit pick is a `--repo` that
`worktree.SelectsOnly` finds selects only the working directory's worktree
repo and no other discovered repo; `--no-worktree` turns it off.
Semantic indexing of worktrees is out of scope.

`worktree.Ensure` builds the index under `worktree-index/` (see Data model)
before the call, and rebuilds it when the fingerprint moves. That is the main
fingerprint plus the size and mtime of every file git status lists, since
git status stays the same while an already modified file is edited again.
A file changed and changed back mid-build leaves that fingerprint as it was.
So a build checks the files it read once it is done. When one is gone, or is
tracked with an mtime within two seconds of the build, it records a
fingerprint that never matches, and the next call rebuilds. A build never writes where a search reads: it fills a fresh generation
directory (`search.NewWorktreeGeneration`) and publishes it by renaming a
new `current` file over the old one (`search.PublishWorktreeGeneration`).
A caller reads `current` once and searches that generation for the whole
call. One call builds at a time, under a flock on the index dir's
`.csl-build` (`search.LockWorktreeBuild`). A second call that finds it held
answers from the published generation, marked `Index.Stale`, and every
surface carries `Index.StaleNote` (stderr on the CLI, `note` on the tools,
the csl_ask footer). With no published generation it waits up to `lockWait`
(2 minutes), then fails with its own error naming the worktree build. Any change rebuilds the whole index: zoekt's delta
builds need commits, and a dirty working tree has none, so reusing
unchanged shards is not on offer. The cost is one read of every file
(about 1.8 s and 43 MB for this repo).

`Ensure` takes a shared flock lease on `.csl-in-use` in the index dir
(`search.LeaseWorktreeIndex`) before it opens or builds, and another on
`.csl-in-use` in the generation it searches (`search.OpenWorktreeGeneration`).
The caller holds both until its search is done (`Index.Close`,
`searchEnv.close`). A remover takes a lease exclusive without waiting,
renames the directory to a `.tomb-` name, lets go, and only then deletes the
tombstone. So it never removes an index or generation in use, and a caller
that opened the lease before the rename finds it gone and starts over on a
fresh directory. The kernel drops a dead caller's leases. Every delete goes
through `search.checkUnder`, which refuses any path not strictly inside a
`worktree-index` root.

A generation that is no longer current goes on the first sweep after its
last reader lets go: after each publish, and on each call that finds the
index current. The index dir's lease mtime is the last use: past
`maxWorktreeIndexes` (16) the least recently used indexes go.

Worktree searches run in-process (`lexical.Local`), since the daemon serves
the main index only, and ignore the repo filter. Results carry finder's
worktree name, `org/repo@branch` (`@<worktree id>` on a detached HEAD),
which tells a reader the branch copy from main. A branch switch moves the
fingerprint, and the rebuild's fresh generation holds only the shards under
the new name.

**Hybrid search (RRF).** `csl hybrid` / `csl_hybrid_search` run the lexical
(zoekt) and semantic (vector) backends independently and collapse each to one
entry per `(repo, path)`. They fuse the two ranked lists with Reciprocal Rank
Fusion: `score = Σ 1/(k + rank)` summed over whichever backend(s) a file
appears in (`internal/hybrid/fuse.go`, default `k=60`). Zoekt exposes no
numeric relevance score, so fusion is rank-only. When the semantic index
isn't built, `Fuse` receives an empty semantic list and results degrade to
lexical-only with `semantic_available=false`.

**Catalog identity.** At discovery, the walker reads a repo's catalog
descriptor from its root. `.csl-catalog.yaml` comes first: a csl-only pointer
file whose single `descriptor:` key names a repo-relative path, for a monorepo
or non-standard layout where the descriptor isn't at the root. Otherwise it
reads `catalog-info.yaml` (Backstage's name), else `service-info.yaml` (the
name thismoon's own descriptors use). The first Component entity wins; `backstage.io/*` and
`catalog.mad01/*` apiVersion groups are accepted at any version, and a
missing apiVersion is accepted. csl keeps
only `metadata.name` (component), `spec.owner` (owner), and `spec.system`
(system), on `finder.Repo.Catalog`. A malformed descriptor is dropped
silently so one repo's YAML never fails the walk; `csl doctor`
(`catalog-descriptors`) surfaces it. Nothing is cached: the descriptor is
re-read on every discovery walk. See docs/adr/0017.

### zoekt query pitfalls

Query-writing pitfalls (AND/OR semantics, filter prefixes, regex escaping)
live in `operating.md` under "failure modes"; `csl_query_validate` / `csl
query` shows the parsed tree whenever a query returns unexpected results.

## Data model & storage

`config.yaml` lives in the config directory (see Configuration). Everything
csl writes lives in the state directory, resolved by `csl.StateDir()`
(`services/csl/paths.go`): `$XDG_STATE_HOME/csl`, or `~/.local/state/csl`
when that is unset. **An install whose `~/.config/csl` holds a
`search-index/` keeps using it for state** — that directory is the probe
`confdir.StateDir` tests (`LegacyStateProbe`), so upgrading moves no files
and re-indexes nothing. The probe runs before `XDG_STATE_HOME` is read, so
that variable alone does not move such an install; `HOME` does, since the
legacy directory sits under it. The probe is deliberate: the fleet recipe symlinks
config.yaml into `~/.config/csl` everywhere, so testing for the directory
itself would strand every provisioned machine on the pre-split path. Every
state path goes through that one resolver; do not join `.config/csl` by
hand.

- **`search-index/`**: the lexical index. `state.json` holds each repo's fingerprint, HEAD, branch, dirty flag, and `indexed_at`, and under `refused` the repos git refused to fingerprint (git's reason, the HEAD signal, when); one or more `<shard-hash>.zoekt` shard files sit alongside it per repo. `search-index/.csl-sync.flock` is the cross-process sync lock (`internal/syncer/lock.go`): an exclusive flock, so one holder at a time across processes and across goroutines of one process, which the kernel drops when the holder exits however it exits. The file is never removed, and `csl index --clean` keeps it (`syncer.IsLockFile`): a waiter that opened a removed file would lock a file no later taker sees. The holder writes its PID into it for the error a refused taker prints. A filesystem that refuses flock (some network and FUSE mounts) fails every writer with `syncer.ErrNoFileLocks`; there is no fallback lock. The holder also takes `search-index/.csl-sync.lock`, the lock file of a csl from before the flock lock (created with O_EXCL, holding the PID, removed on release; `internal/syncer/legacy.go`), so an older csl still running after an upgrade steps aside for a newer one and the newer one steps aside for it. It counts that file stale when it holds no PID after 10 ms or names a dead process, a zombie, itself, a live process not named csl, or a csl that started more than 2 s after the file was last written, so did not write it (`startedAfterWrite`; only where the kernel gives a process's wall-clock start, which macOS does and Linux, in boot ticks, does not reliably). A file naming any other live csl keeps the lock, and since a csl of this version that holds the lock always holds the flock too, the error does not say what that process is: it names the file and the PID and says to remove the file if that process is not indexing. Between an older and a newer csl the exclusion is the older csl's own, with the gap between creating the file and writing the PID that it reads as stale; closing it would take a hard link, which some filesystems lack, the reason an earlier version of this lock was dropped. The mixed state ends on its own: the recipe's restart hook restarts `csl web` when the binary changes, and `csl mcp` runs the new binary from the next agent session. `csl sync` and the `csl web` background refresh take the lock for the whole pull + index phase. Each pull in that phase is bounded by `pullTimeout` (5 minutes, `internal/syncer/pull.go`) and killed with its whole process tree, so a hung remote fails that repo instead of holding the lock. The git calls that read a repo's state under the lock (`search.Fingerprint`, `DirtyInfo`, `AheadBehind`, through `gitOutput` in `internal/search/git.go`) are bounded by `search.GitTimeout`, 5 minutes like `pullTimeout`, since the bound is there to stop a hung git holding the lock forever, not to cap a slow repo. At the bound git alone is killed: it stays in csl's process group so a Ctrl-C reaches it, and a `WaitDelay` keeps a child holding its output pipe from blocking the return. A killed git (`search.ErrGitTimeout`) is never a refusal (`RefusalOf`): `CheckStaleness` lists its repo in `StalenessResult.TimedOut`, neither fresh nor stale, and `csl sync`, the web refresh and `csl index` build and record nothing for it in that run, keep its entry and shards, run no second git on it, print one warning line naming it and the bound (`search.TimedOutWarning`; the refresh logs it), and try it again next run. The single-repo writers (`csl index --repo`, `--drain`, `csl_repo_reindex`) fingerprint before they build for the same reason, and `csl_repo_info` and `csl_repo_health` report a timeout as `action: error` with the reason in `error`. Every other index writer takes the lock too: `csl index` in all its forms, `csl search`'s foreground and background reindex, the build of never-indexed repos in `csl search` and `csl count` (`internal/indexbuild`), `csl_repo_reindex`, and a docs search merging its refresh into the docs index (merge and save only; it embeds before it takes the lock). `csl sync` and `csl index`, which a person types, wait up to `syncer.CommandWait` (2 s) for a holder and then fail naming its PID. Everything else takes it without waiting: the `csl web` refresh skips the cycle, `csl_repo_reindex` fails naming the PID, the query-time builds step aside and say how many repos wait, and the docs search steps aside too. So no two writers ever overlap on shards or `state.json`. Each full sync (`csl sync` or a background refresh, not a single-repo run) removes the shards and `state.json` entries of repos that discovery no longer returns, keeping the ones `hooks.post_merge.exclude` hides (`search.PruneOrphans`).
- **`worktree-index/`**: one throwaway lexical index per linked worktree a call named, in `<dir-name>-<hash of the path>/` (`search.WorktreeIndexDir`). Each holds the `.csl-in-use` lease file, the `.csl-build` build lock, and a `current` file naming the published generation. The generations sit beside them as `g-<random>/`, each with its shards, a `state.json` recording the worktree's path and fingerprint, and its own `.csl-in-use`. `search.PruneWorktreeIndexes` deletes an index whose worktree path has no `.git` left, and a directory that publishes no generation and is older than an hour (an abandoned first build). It also deletes any `.tomb-` directory a crash left and, past 16 indexes, the least recently used. It skips any index a caller holds a lease on. It runs at the start of every worktree call and in every full sync, so the whole tree can be deleted at any time.
- **`semantic-index/`**: per-repo vector stores. Embeddings come from a local Ollama server (jina-code-v2 by default, overridable via `semantic.embed_model`/`semantic.dim`/`semantic.ollama_url`); no model files live on disk here. A tracked symlink is never read (`gitTrackedFiles` uses `Lstat`). A file whose vector `checkVector` refuses (`ErrBadVector`) is left out, its old entry dropped, and listed in `IndexStats.Refused`; the repo's other files are saved, `csl sync` prints a warning per file, and `csl index --semantic-all` prints one too and exits 1 after the last repo, as `csl index --docs` does.
- **`docs-index/`**: the docs index, one store per configured docs source (`<org>_<repo>.gob`, the name lowercased), in the same gob format as `semantic-index/` (`semantic.Store`). A store records its model name as well as its width, chunker version and model pin (`Store.builtWith(model, dim, sha)`, exact match), and a change of any of them rebuilds it; a store built before a pin was set is left out of search until rebuilt, with no migration code. `model-file.json` beside the stores is the pin's hash cache (resolved path, size, mtime ns, sha256, hashed_at; atomic write, mode 0600), written only under a pin and best-effort: a failed write is ignored and never changes a verdict. `semantic.PruneDocsStores` removes the store of a source the config no longer lists on every build; with the docs index disabled nothing runs, so no store is pruned. No state.json: freshness is the per-file content hash. The build and a docs search share one rule for it: `planDocs` (docs.go) lists what a pass changes with no model call, and both embed through `embedDocsFile` (store-free) and `docsEmbedding.put`. A refused vector (`ErrBadVector`) fails only its file: `Store.refuse` drops its old entry and records the refused content's hash (`Store.refused`, gob field `Refused`, absent in older stores and ignored by older csl), and `docsPlan.skipRefused` keeps a search from sending that content again; a build sends it again. A docs search runs that plan on every store it reads (`DocsRefresh`, docs_refresh.go), after the query embed: hashing every file costs 13 ms for 389 notes and 24 ms for 413 in a large repo, so there is no size and mtime shortcut. When the files to embed fit `DocsRefreshMaxFiles` (5, about 2 s at 0.4 s per median note) and `DocsRefreshMaxBytes` (48 KB together, about 3 s at the measured 16 KB a second) it takes an in-process gate (`docsRefreshGate`, so two searches in one MCP server take turns), re-plans from the store file, runs Prepare and embeds with no lock held, then takes the sync lock without waiting only to read the store again, merge and save (about 50 ms for a 389-note store). Under the lock it reads the store file again every time, since an identity, size and mtime check (`sameStoreFile`) can miss a save where inodes are reused and mtimes are whole seconds; only the re-plan before the embed uses that check, where a miss costs model time only. `mergeDocs` then merges only files whose stored entry is still the one planned (`docsPlan.unchanged`), and counts a file another writer already stored with the embedded content hash as done; a store rebuilt another way or moved gets no merge. With the lock held elsewhere, or that check or the save failing, the answer uses the merge in memory and the store file stays as it was. Over either bound, Prepare failing or an embed failing, it embeds nothing more and answers from the store as loaded, but still drops the gone files under the same lock rules. `DocsResult.Changed` (the note `N file(s) changed since the build: run csl index --docs`) counts the files the store file still lacks after the search, refused ones included. Dropping files needs no Prepare and ignores both bounds. It plans only built stores and only the files under the search's path filter, against the checkout the store records (`planBuilt`; finding the current one takes a discovery walk, and re-pointing a moved store is a build's job), so a missing or stale store still waits for a build. `DocsStatus` counts the same plan per built store (`DocsSourceStatus.Changed`). A file reached through a symlink is never embedded: `trackedFiles` returns tracked symlinks apart, and `linkFree` catches a folder a link stands in for; the build report lists each as skipped (`DocsStats.Excluded`). A configured path that holds no file to embed is a warning line (`DocsStats.EmptyPaths`), and `--docs --status` reads the same from the store; neither fails the build.
- **`search-daemon.sock`**, **`search-daemon.pid`**, **`search-daemon.log`**: the search daemon's Unix socket, PID file, and rotated log (`lumberjack`, 5 MB / 1 backup). The daemon answers every RPC, `Shutdown` included, from any process that connects. So `Serve` makes the state directory 0700 before it listens, narrowing one that exists wider, and the socket 0600 right after. The directory mode covers the moment between bind and chmod; the umask is left alone because it is process-wide.
- **`reindex.queue`**: repo paths appended by the suspenders `csl-reindex` post-merge hook after an ad-hoc `git pull`, drained by `csl sync` or `csl index --drain`.

`make install` copies the binary to `$PREFIX/csl`, defaulting to `~/code/bin`.

## Build / install / test

**Needs cgo.** Code chunking compiles tree-sitter grammars
(`smacker/go-tree-sitter`) via cgo with no build-tag opt-out. Release
artifacts build natively on a macOS arm64 runner with `CGO_ENABLED=1`
(the grammars compile statically into the binary, so the tarball is
self-contained); the fleet still installs from source via ralph. Embedding
needs no native libs — it goes over HTTP to a local Ollama server
(semantic/hybrid features only; lexical search has no Ollama dependency).

```bash
make build    # ./csl binary (build metadata via ldflags, from ../../buildinfo.mk)
make install  # build + cp to $PREFIX/csl (default ~/code/bin) + codesign
make test     # go test -timeout 120s ./... (unit tests use a fake embedder, no ollama needed)
make lint     # golangci-lint run ./...
```

**Tests and hand runs stay off the real config and state.** In a test
binary, `csl.GuardTestPath` panics when the state directory or the default
config file resolves outside the temp folder. A package whose tests reach
either runs them under `sealtest.Main` from its `TestMain`
(`internal/sealtest`): it points `HOME` and both XDG roots into one temp
folder and unsets `CSL_CONFIG`. A hand run of a built binary needs the same
four, since `XDG_STATE_HOME` alone loses to an index under `~/.config/csl`.
Run `make build` first (`go run` under that `HOME` starts from an empty build
cache), then:

```bash
T=$(mktemp -d) && env -u CSL_CONFIG HOME=$T XDG_CONFIG_HOME=$T/config XDG_STATE_HOME=$T/state ./csl <command>
```

A search there starts a daemon from the scratch binary; stop it with the
same `env` prefix and `./csl search --stop` before you delete `$T`. The
prefix moves files only: `csl web` there also needs a `--port` of its own,
since the installed web UI holds 7424.

## Configuration

Config resolution: `--config` (a persistent flag), else `CSL_CONFIG`, else
`config.yaml` in the XDG config dir (`$XDG_CONFIG_HOME/csl`, else
`~/.config/csl`). The cobra root pins the resolved path via
`config.SetPath` in `PersistentPreRunE`, so the CLI, the MCP server, and the
search daemon started from a process all read the same file. A subcommand
that adds its own `PersistentPreRunE` would silently break that. `csl config`
prints the path, whether it loaded, and the settings in effect. Full
reference: `config.md`.

**Zero-config first run.** `Load` returns defaults for a missing file
(`Loaded` false, `Path` set) and an error only for one that exists and cannot
be parsed, so no command needs its own missing-file branch. Commands report
the resulting empty repo list through `cfg.EmptyResultHint()`, which names the
file to create; when a config IS loaded and still yields nothing, that stays an
error. In `csl doctor` the same case is a `doctor.Skip`, so it renders as
`ok config-loads (...)` and reaches the `csl_doctor` tool as a `skipped`
check carrying the path.

Key sections:

- **`dirs`**: directories to walk for git repos.
- **`index.hosts`**: allowlist of git remote hosts. Only repos whose origin remote matches a listed host are indexed; repos with no remote are dropped whenever the list is set. The host is the literal text of the remote URL (an SSH alias counts as the host). Omit to index all repos. `csl repo --list --skipped` shows what it dropped.
- **`index.allow_hidden_dirs`**: hidden directory names the file walk enters on top of the built-in `.github` and `.claude` (names, not paths; `.git` is refused at load). Files under an allowed hidden directory are indexed only when git tracks them. The walk (`search.WalkRepo`, `internal/search/walk.go`) is the one home of the skip rules; a change to what it visits needs an `indexFormatVersion` bump. The directory names, the size limit (`cslignore.SizeMax`, which the builder takes too) and the `.cslignore` matcher sit in `kit/cslignore`, shared with belt's large-read guard, so a change there reaches both.
- **`hooks.post_merge.exclude`**: repos to skip during `csl sync` / index (by absolute path or org/repo name). `hooks.post_merge.enabled` gates the deprecated `csl hooks install` (see Commands); the exclude list itself is still live and shared with `csl sync`.
- **`sync.concurrency`**: parallel pull workers for `csl sync` (default 8).
- **`semantic.enabled`**: whether the search daemon loads the semantic index and embedder at startup. Off by default; lexical search works either way.
- **`semantic.sync`**: whether `csl sync` also re-embeds changed repos after the lexical reindex (best-effort, never fails the sync). Off by default.
- **`ask.backend` / `ask.model` / `ask.effort`**: the worker csl_ask and `csl ask` hand a question to. `backend` empty auto-selects in kit/llm's order (LiteLLM when `LITELLM_BASE_URL` is set, the claude CLI on PATH, OpenRouter when `OPENROUTER_API_KEY` is set); `model` defaults to `csl.DefaultAskModel` (claude-haiku-5-5) and `effort` to `csl.DefaultAskEffort` (low), both in `facts.go`. Not validated at load, like `mcp.response_format`: an unknown backend or effort fails every ask call naming the key, and the `ask-backend` doctor check FAILs on it.
- **`semantic.docs.enabled` / `semantic.docs.embed_model` / `semantic.docs.dim` / `semantic.docs.sources`**: the docs index, independent of `semantic.enabled`. `enabled` is off by default; `Config.DocsEnabled()` (enabled and at least one source) is the one check every docs build, search, sync pass and tool registration goes through, so a shared config can list sources on a machine that keeps the index off. `enabled: true` with no source fails the load. Each source is a `repo` (org/repo, matched case-insensitively against discovery) plus `paths` (repo-relative folders or files, at least one; `"."` alone is the whole repo). Load cleans each path and refuses a source with no paths, `"."` beside other paths, an absolute path, one with `..`, and a repo listed twice (`cleanDocsSources`). One rule matches a path at build time, the search filter and the lexical docs scope (`docscope.UnderPath`): a folder holds what is under it, a file matches itself, and matching is case-sensitive. The source list also scopes `csl search --docs` and csl_search's `docs` (`lexical.DocsScope`), which need no model and ignore `enabled`: `enabled` gates the model part only. Disabled means no Ollama call, no `csl_docs_search` tool, a silent skip in `csl sync` and the refresh, and stores on disk left as they are; `csl index --docs` prints `mcpserver.DocsDisabledNote` and exits 0. The model defaults to `semantic.DefaultDocsModel` (qwen3-embedding:0.6b) at `DefaultDocsDim` (1024), and shares `semantic.ollama_url`.
- **`semantic.docs.model_sha256`**: the docs model pin, a literal SHA-256 (64 hex, lowercased at load by `cleanModelPin`; any other form fails the load). Empty is no pin and the behaviour of before. Set, `NewDocsEmbedder` gives the embedder a `modelPin`, and the first line of `OllamaEmbedder.embed` runs `CheckModelFile` (not fresh), so `Embed`, `EmbedQuery` and `Unload` send nothing past a failed check; it runs per request with no in-memory memo, so a model swapped mid-build stops the build (`BuildDocs` ends on a `*PinError`). `CheckModel` (the build's `Prepare` hook) runs it fresh instead of the tags lookup; under a pin `BuildDocs` runs `Prepare` before it prunes or resolves anything, so `csl index --docs` and each sync pass check once even with nothing to embed (`DocsIndexer.Embedded` then reports whether a file was sent, for the unload). The check: `POST /api/show` (5 s), the modelfile's first command must be `FROM` naming an absolute `sha256[-:]<hex>` blob, and any later raw line starting `FROM `, `ADAPTER ` or `DRAFT ` refuses (quoting is never honoured, so template or license text cannot hide or forge a line); a name digest unlike the pin is a mismatch with no file read; a non-loopback `ollama_url` refuses; a cloud model refuses (a `:cloud` or `-cloud` name before any request, or `remote_host` / `remote_model` in the show answer); the blob's symlinks are resolved and the regular file it reaches is hashed (cache keyed by the resolved path, size and mtime), and a file that changes while hashed refuses. Once the hash matches, `checkManifests` (modelpin_manifest.go) reads every manifest Ollama 0.40.19 could resolve for the name under the models folder the blob sits in (`<models>/blobs/`): both layouts (`manifests-v2/` symlinks and legacy `manifests/` files), both public host spellings, case-insensitive name matches, and the entries of a manifest list whose blob is present. Each needs the pin as its one `image.model` layer beside inert text layers; a second model layer (Ollama loads it as a shard that `/api/show` never prints), a projector, adapter, draft or tensor layer refuses. It fails closed: no manifest, an unparsable one, an unknown manifest or layer type, a blob outside `blobs/`, or an unknown entry in the models folder refuses with `the Ollama version may be newer than csl knows`; dot entries and a `lost+found` folder (`fsckFolder`, a folder only, never a file or link) are allowed. Known weights beside or instead of the pin (`extraWeightsError`: a second or other model layer, a projector, adapter, draft or tensor) are `mismatch`; every other refusal there is `unchecked`. A name ending in `:` is refused, as Ollama 0.40.19 refuses it (`TestParseOllamaNameEmptyTag`). States `off`, `match`, `mismatch`, `unchecked`; only the first two let an embed through. Every error is a `*PinError`, `docs model pin: <detail>; csl doctor runs the check (docs-model-pin)`. `semantic.DefaultDocsModelSHA256` is the file csl publishes for the default model; it never pins, it lets status and doctor say a hash is that file, and `TestSemanticDocNamesPublishedHash` ties it to `docs/semantic.md`.
- **`semantic.ollama_url` / `semantic.embed_model` / `semantic.dim`**: the Ollama server and embedding model (defaults: `http://localhost:11434`, `unclemusclez/jina-embeddings-v2-base-code:f16`, 768). Per-machine — a smaller machine can point at a smaller model. Changing model or dim triggers a full re-embed on the next index run.
- **`daemon.idle_timeout_minutes`**: how long the search daemon stays alive with no queries (default 10).
- **`refresh.enabled` / `refresh.interval_minutes`**: the background index refresh in `csl web` — a periodic run of the same engine as `csl sync`, sharing its lock. Default enabled, every 15 minutes; manual refresh from the `/refresh` page works even when disabled.
- **`web.base_url`**: where the csl web UI is reachable, used by `csl_show_file` to build the links it opens. Unset derives it from the resolved port (`CSL_PORT`, else 7424) via `csl.BaseURLForPort`; set it to `http://csl.this` when fronted by d-man. `csl web --port` only moves the process it starts, so a permanent move needs `CSL_PORT` or this key.

A repo can also carry a `.cslignore` at its root — one glob per line, `#` comments, trailing `/` for whole trees, leading `/` to anchor at the repo root. It filters both indexes (lexical zoekt and semantic); check its effect with `csl semantic files --skipped <path>`.

`csl sync` discovers repos via `FilteredWalk(cfg.Dirs, cfg.Index.Hosts)`, pulls them (ff-only), and reindexes any that changed. Newly discovered repos that have no entry in `state.json` are also indexed on first sync.

## HTTP API

Owned by `csl web --port 7424` (default port 7424; binds `127.0.0.1` only).
Typically run as a background service: `t-man add --name csl-web -- csl web --port 7424`.

- `GET /`: the search UI (embedded `index.html`).
- `GET /health`: the repo-health page (fleet git state, backed by `/api/repo_health`).
- `GET /refresh`: the index-refresh page — background loop state, per-repo last refresh outcome and indexed-at, manual refresh buttons.
- `GET /file?repo=&file=&start=&end=`: the file-view page — renders a file section like a search match, with expand-to-full-file and copy-path controls. The URL carries all state; `csl_show_file` builds and opens these links.
- `GET /api/search?q=&mode=files_with_matches|content&repo=&lang=&file=&case=yes&limit=&context=`: lexical search, JSON.
- `GET /api/semantic_search?q=&repo=&lang=&k=&expand=`: semantic search, JSON.
- `GET /api/hybrid_search?q=&repo=&lang=&limit=&rrf_k=&expand=`: hybrid (RRF) search, JSON.
- `GET /api/read?repo=&file=&start=&end=`: read a line range from a repo file; the response also carries `localPath`, `fileURL`, `totalLines`, and `truncated` for the file-view page.
- `GET /api/repos`: list discovered repos.
- `GET /api/repo_health?all=`: fleet git-health sweep (dirty counts, ahead/behind upstream, suggested action per repo); only repos needing attention unless `all=true`.
- `GET /api/refresh_status`: background refresh loop state plus per-repo last refresh outcome and `indexed_at`.
- `POST /api/refresh?repo=`: queue a manual refresh (everything, or one repo by `org/repo` name); 202 on queue, 409 while one is already running.
- `GET /healthz`: health check.
- `GET /version`: the four-key build metadata object (`version`, `commit`, `tag`, `build_time`), the consumer `/version` contract every webkit-mounted tool implements (see Shared UI: webkit).
- `GET /webkit/*`: shared UI assets, mounted via `webkit.Mount(mux)`.
- `GET /assets/*`: csl's own static assets (`app.css`, `app.js`).

All handlers run the same daemon-first-then-fallback search path as the CLI and MCP server.

Every route sits behind `guard` (`internal/web/server.go`, `httpserve.LocalOnly`, docs/adr/0011): a `Host` that is not `localhost`, `127.0.0.1` or `[::1]` with the web port is a 403, so a page on a name rebound to `127.0.0.1` reads nothing, and a POST from another origin is a 403, so a page cannot start a refresh. d-man's proxy sends the backend address as the `Host`, so `http://csl.this/` passes. A handler test that uses `httptest.NewRecorder` calls `routes()`, since the Host check needs a listener's address.

## Commands

CLI subcommands beyond `web` and `mcp` (see HTTP API and MCP tools above/below):

- **`csl search <pattern>`**: search across all indexed repos. `--repo/-r`, `--lang/-l`, `--file/-f`, `--limit` (50), `--output-mode/-o` (files_with_matches\|content), `--context-lines/-C`, `--case-sensitive`, `--reindex` (synchronous re-index first), `--docs`, `--json`, `--toon`. `--serve` starts the search daemon in the foreground (there is no separate `csl serve`); `--stop` stops it. Content mode prints ripgrep `--heading` style blocks (`repo/path` header, `LINE:COL:match` with the 1-based match column as in ripgrep `--column`, `LINE-context`, `--` between gaps). It merges nearby hits into one block per context window via `search.Blocks`. That is the same grammar and code the `csl_search` text format uses except that the MCP text form prints `LINE:match` without the column (`search.RenderOptions.Column`). `--repo` matches case-insensitively (`lexical.RepoFilter`, as csl_search does). A malformed query is refused with the fix (`lexical.CheckShape`). An empty first search goes through `lexical.ExplainZero` with the CLI's `cliSurface`, whose notes name `csl repo --list` and `csl index` instead of the MCP tools. Text and `--toon` print the relaxed line before the results and the hint after them, both on stderr. `--json` prints an object: `matches`, one entry per line, plus `relaxed_query`/`dropped_terms` or `zero_result_hint`. There is no `--offset`; page with a high `--limit` and a shell pipe. `--worktree <path|name>` searches one linked worktree's own index instead (see How it works), `.` being the one the working directory sits in. The working directory alone never picks a worktree; a `--repo` that selects only its worktree's repo does, unless `--no-worktree` is set, and a stderr line then says so. The worktree path mutes the standard logger, since zoekt logs every shard it loads in-process. The same `--worktree` / `--no-worktree` pair and `--repo` rule (`worktreeFlags` in `internal/cli/worktree.go`) sit on `csl count`, `csl read`, `csl outline` and `csl ask`, each printing the same stderr line. `--docs` keeps the search to the docs sources (`lexical.DocsScope`): `docscope.Resolve` picks each source's main checkout the way the docs index does, `docscope.Query` turns the sources into one zoekt group per source (repo anchored, paths anchored and case-sensitive, markdown extensions from `grammar.Extensions`), and `SearchOptions.Scope` carries it. `ScopedPattern` ANDs it with the pattern as `( pattern ) ( scope )` and the daemon receives that as its pattern, so the wire format is unchanged and an older running daemon still applies the scope; `DocsScope.Apply` refuses a pattern that does not parse alone, since a stray parenthesis could close the group early. Limits, the zero-result counts and the relaxed rerun all run under the scope. It needs no model and works with `semantic.docs.enabled` off; with no source listed it fails naming the config file, a source left out gets a `docs:` stderr line, and it is mutually exclusive with `--worktree` and skips the `--repo` worktree pick. The lexical index walks the checkout and the docs index lists tracked files, so an untracked markdown file in a source is the one difference; both skip symlinks.
- **`csl count <pattern>`**: count matches across indexed repos. `--repo/-r`, `--lang/-l`, `--group-by` (repo\|language), `--names` (with `--group-by`: only the group names, one per line, no total; the uncapped way to list every repo that matches a pattern), `--docs`, `--json`. As in search, `--repo` matches case-insensitively (`lexical.RepoFilter`) and a malformed query is refused with the fix (`lexical.CheckShape`) before the config loads. `--docs` is search's `--docs` for a count: the same `docsScope` helper resolves the sources and prints the `docs:` lines, `DocsScope.ApplyCount` sets `CountOptions.Scope`, and `CountOptions.ScopedPattern` sends it inside the pattern as a search does. The same refusals hold (no source listed, cobra's mutual exclusion with `--worktree`), and it skips the `--repo` worktree pick. `ensureCountDaemon` is the test seam that keeps a count in-process.
- **`csl query <pattern>`**: validate and parse a zoekt query without running a search. `--json`.
- **`csl read <file> --repo <name>`**: read a file from a repo with line numbers. `--repo/-r` (required unless `--worktree` is set), `--start-line`, `--end-line`, `--worktree`, `--no-worktree`, `--json`.
- **`csl ask <question>`**: the CLI form of csl_ask; it calls `mcpserver.Ask` with the same request the tool builds, so both share one corpus builder and one search path. `-q/--query` (repeatable, 1 to 10), `--repo/-r`, `--lang/-l`, `--file/-f`, `--max-files` (20, max 100), `--max-lines` (6000, max 20000), `--per-repo`, `--json`. `--files-from -` reads `org/repo/path` lines from stdin (the `csl search` files output, so `csl search ... | csl ask "q" --files-from -` works), or from a named file; it excludes `-q` and the three filters. Text prints the answer on stdout and the footer on stderr; `--json` prints the tool's JSON object. A Ctrl-C cancels the worker call (the claude CLI backend is a child process).
- **`csl outline <repo> [path]`**: the ranked outline `csl_outline` returns, as text or `--json`. `--kinds` (comma-separated; fields, enumerators, and headings are out by default), `--limit` (100, max 500), `--include-tests`, `--max-files` (20000). The repo resolves by the MCP rule, case-insensitive regex matching exactly one repo (`finder.MatchOne`, shared with the tools). With `--worktree` the arguments are only the optional path.
- **`csl repo [query]`**: interactive picker over discovered repos. With a query, prints the single matching repo's path (case-insensitive substring on org/repo; errors on zero or multiple matches); a query also filters `--list` output. `--component`/`--owner`/`--system` narrow by the repo's catalog descriptor (case-insensitive substring on `metadata.name`/`spec.owner`/`spec.system`; a repo with no descriptor never matches). All filters compose (AND); catalog filters alone open the picker over the narrowed set, or print the path directly when exactly one repo is left. `--list` (non-interactive), `--json`/`--toon` (imply `--list`, rows gain `component`/`owner`/`system` when present). `--skipped` (implies `--list`) prints the repos discovery dropped instead, tab-separated name/path/reason, from `cfg.DiscoverReposReport()` (`finder.Dropped` carries a `Kind`: host, no-remote, excluded); with `--json`/`--toon` each entry also carries `remote` and `host`. When a filter drops every repo, `cfg.EmptyDiscoveryHint(dropped)` names the filter and counts instead of the plain "no git repos found" hint; a zero query errors with `no repos match query "<set fields>"`. The picker is csl's own (`internal/picker`, tcell + go-fuzzyfinder's matching package), not go-fuzzyfinder, because it needs to color parts of a line: `org/repo  <component>  owner:<owner>  system:<system> @ <path>`. The component is shown only when it differs from the repo's short name, matched characters are green, and `NO_COLOR` disables all color. Space-separated query words are independent fuzzy terms that must all match (fzf extended search, `internal/picker` `findAll`). The query line has readline editing keys (cursor motion by rune and word, deletion on either side). The selected row's band is derived from the terminal background (`internal/picker/theme.go`). An OSC 11 query on /dev/tty runs with a 100ms poll before tcell starts. The band is stepped toward white on dark and black on light, with a bright-black palette fallback. Dim text is lifted to the default foreground.
- **`csl doctor`**: run the self-checks, one ok/FAIL line per check. The config check requires the file to parse, and to set at least one dir when the file exists. No file at all passes with a note naming the path to create. The repos-discovered check is a plain ok when every walked repo made it in, and a Skip note with the dropped counts when a filter removed any. It reports FAIL naming the filter when a loaded config discovers nothing. Then come the state file and index freshness checks. Index freshness gives a Skip note when repos exist but nothing is indexed yet, since the first search builds it. It reports "no repos to check" when repos-discovered already failed, and FAIL only for stale or dirty repos against an existing index. Shard integrity and search-server responsiveness follow. The ask-backend check reports the worker csl_ask would use as ok with a note (backend, model, effort), and notes a missing one, since search works without it. It FAILs only on an `ask.backend` or `ask.effort` value kit/llm cannot run. The docs-model-pin check hashes the docs model file afresh against `semantic.docs.model_sha256`: a match passes as a Skip note naming the hash (the ask-backend pattern, so csl_doctor shows it `skipped`), no pin passes naming the name's digest, a disabled docs index passes with no model call, and a mismatch or an undecided check FAILs. The catalog-descriptors check is ok when every descriptor discovery found reads cleanly, with a note when no repo carries one. It reports FAIL naming each unreadable descriptor, and is skipped when repos-discovered already failed. Web-only reachability and version-skew probes also run against the effective web base URL (search works with both failing). `--repair` (reset a corrupt state file). The list lives in `internal/selfcheck` and is also served as the `csl_doctor` MCP tool.
- **`csl config`**: print which config file csl reads, whether it loaded, and the settings in effect once defaults are applied. `--help` carries an annotated reference of every key and of the `CSL_*` environment variables.
- **`csl index`**: manage the search index; by default re-indexes only stale repos. `--all` (full lexical + semantic), `--lexical-all`, `--semantic` (also build the semantic index), `--semantic-all` (semantic-only rebuild; needs Ollama running with the model pulled), `--docs` (bring the docs index in step with `semantic.docs.sources` when `semantic.docs.enabled` is on; with `--status`, the model file lines `model file pinned:` / `model file seen:` / `model file check:` and a per-source table with `CHANGED` and `PIN` columns, or a `--json` object with `model_check` and each source's `changed` and `model_sha256`, instead, or "disabled" and the configured sources while off; the status check is not fresh and bounded by `semantic.PinStatusTimeout`, 2 s). `--status`, `--repair` (validate shards, drop corrupted ones), `--clean` (delete the index, keeping the sync lock's file), `--drain` (batch-index repos from `reindex.queue`), `--repo <path>` (single repo), `--json`. Every write, `--clean` and `--repair` included, holds the sync lock; while another writer holds it, the command waits up to 2 s and then fails naming the holder's PID.
- **`csl semantic <query>`**: search by meaning via vector embeddings. `--repo`, `--lang`, `--k` (10), `--expand`, `--json`. Requires `csl index --semantic-all` first.
- **`csl semantic docs <question>`**: the CLI form of csl_docs_search; it calls `mcpserver.DocsSearch` and prints `mcpserver.RenderDocsText`, so both surfaces share one path and one text form, the store refresh and its `note:` line included. `--limit` (10), `--repo` (case-insensitive regex), `--path` (a folder or one file, matched like a source's paths), `--json`. Not `csl docs`, which prints the operating doc. With the docs index disabled, `DocsSearch` returns `DocsDisabledNote` as its error, so the command exits 1; with nothing built it prints the note on stderr and exits 0.
- **`csl semantic files [path]`**: classify every tracked file under a path with the indexer's skip rules, without embedding. Default output lists the files that would be embedded; `--skipped` lists filtered files with reasons; `--json` dumps every decision.
- **`csl hybrid <query>`**: lexical + semantic, RRF-fused. `--repo/-r`, `--lang/-l`, `--limit` (50), `--rrf-k` (60), `--expand`, `--json`.
- **`csl sync`**: pull all repos (parallel, ff-only) and batch-reindex the changed ones in one process, one `state.json` write. `--concurrency` (0 = config default, fallback 8), `--dry-run`. Skips repos on a non-default branch, in detached HEAD, with a dirty tree, without a remote, or matching `hooks.post_merge.exclude`. Also drains `reindex.queue`, prunes the worktree indexes whose worktree is gone (full runs), and, when `semantic.sync: true`, re-embeds changed repos. It posts its `sync complete` event to the events service only when the run pulled, reindexed or pruned something, or a pull failed (`syncChanged`): an all-current run is the common background refresh, and its event would push real ones out of the events cap. While the background refresh in `csl web`, or another index writer, holds the sync lock, it waits up to 2 s (`syncer.CommandWait`) and then fails naming the holder's PID instead of racing; the engine is shared with that refresh via `internal/syncer`.
- **`csl hooks`**: **deprecated.** csl no longer manages post-merge hooks; suspenders is the single git-hook manager, feeding `reindex.queue` via a `csl-reindex` post_merge entry that csl still drains (`csl sync` / `csl index --drain`). `csl hooks install` prints a deprecation notice and still writes the legacy hook when `hooks.post_merge.enabled` is set. `csl hooks uninstall` removes any csl-managed post-merge hook; `csl hooks status` (`--json`) reports per-repo hook state. Migration: run `csl hooks uninstall`, then add the `csl-reindex` entry to suspenders' `post_merge` config.
- **`csl docs`**: print the embedded operating doc (`operating.md`, rendered with the resolved paths). `--claude-md` prints the embedded csl rules fragment (`claude-md.md`) instead. That file is the one copy of the agent-facing csl rules. The csl recipe links it to `~/.claude/CLAUDE.csl.md`, a path the consuming repo's global CLAUDE.md imports, so the target must not move. The eval harness uses it as its default steer file. `claude_md_test.go` checks it names every tool `csl mcp` registers. It also checks that the fenced block under "Add this to your CLAUDE.md" in `README.md` is a verbatim excerpt of it. `internal/cli/claude_md_test.go` checks every command and flag in its CLI block and inline `csl ...` spans against the cobra tree. Edit the fragment, then recopy the README excerpt if the routing section changed. `--claude-md --cli` prints `claude-md-cli.md`, the CLI-only form for a machine with csl on PATH and no `csl mcp` registered: it names no `csl_*` tool (`TestClaudeMDCLINamesNoTool`), and its `### CLI` and `### Query syntax` sections must match the full fragment byte for byte (`TestClaudeMDCLISharesSections`), so edit those two in `claude-md.md` and copy them over. The cobra-tree gate runs over both files.
- **`csl shell-init <zsh|bash>`**: print the `repo` and `repo-sync` shell functions for `eval "$(csl shell-init zsh)"`. `shell_init_test.go` asserts the bodies match `[shell.functions]` in `recipes/csl/recipe.toml`, so change both or neither.
- **`csl version`**: print the bare version token (the git commit built from). `-o/--output text|json`; `-o json` prints the full build metadata object (`version`, `commit`, `tag`, `build_time`).

## MCP tools

`csl mcp` starts the MCP stdio server and registers nineteen `csl_*` tools
(`internal/mcpserver.New()`). Handlers reuse the same daemon-first-then-fallback
path as the CLI, so zoekt shards stay mmap'd across calls in a session.
csl_search, csl_search_multi and csl_count on the main index name the
repos in their scope the index never held in `note` and build nothing
(`internal/mcpserver/missing.go`, see How it works). Those three and
csl_ask share one walk of the repo dirs for `discoveryTTL` (5 seconds,
`internal/mcpserver/discovery.go`), so a burst of calls walks once.
`csl_semantic_search` and `csl_hybrid_search` are registered only when
`semantic.enabled` is true; `csl mcp` passes `cfg.SemanticEnabled()` to
`New` as `mcpserver.Options`, so a machine with semantic off does not
advertise those two, and the web UI gates its modes the same way.
`csl_docs_search` has a gate of its own, `Options.DocsEnabled`, which `csl
mcp` sets from `cfg.DocsEnabled()` (`semantic.docs.enabled` with at least
one source, see `mcpOptions`), whatever `semantic.enabled` says. With all three off the server advertises
the other sixteen.

`csl_search`, `csl_read`, `csl_repo_lookup`, and `csl_repo_info` set
`_meta["anthropic/alwaysLoad"]: true`, so Claude Code loads their schemas at
session start instead of deferring them behind tool search. Every loaded
schema costs context in every session, so keep the set to the tools nearly
every session calls. csl_ask is the one exception, and only where a worker
resolves. Deferred, it was never picked over a whole-file read of a named
file, so its description has to be in view from the start. `csl mcp`
resolves the worker once at startup (`ask.NewWorker` on the loaded config)
and passes the result as `Options.AskWorkerResolved`. With no backend, or a
config that fails to load, every csl_ask call would fail, so the tool stays
registered but deferred. `TestAlwaysLoadMeta` pins the set for both values.

`csl_search`, `csl_search_multi`, `csl_count`, `csl_read`, `csl_outline` and `csl_ask` also take `worktree` (the embedded `worktreeParam`): a linked worktree's path, or its `org/repo@branch` name matched like a repo name among the discovered repos' worktrees (`worktree.Resolve`). It points the call at that worktree's own index or files (see How it works) and replaces `repo`, which is why `repo` is no longer required on csl_read and csl_outline; the handler refuses a call with neither. A worktree whose main checkout the config drops (`index.hosts`, or `hooks.post_merge.exclude` on the main checkout's path or `org/repo` name) is refused with the drop reason `csl repo --skipped` prints. The parameter description stays one short line, since it loads on six tools in every session; this doc and `csl docs` carry the rest. A file list in csl_ask may name the worktree's files beside the main checkouts'.

Every tool accepts `response_format`: `text` (default) | `json` | `jsonl` |
`toon` | `csv` | `markdown-kv` | `xml`. Precedence: the tool parameter, then
`mcp.response_format` in config.yaml, then the built-in default `text`; an
unknown value in either place is an error that names its source. The return
shapes below are the `json` form, the object every tool returned before the
parameter existed. `text` is tool-specific (csl_search: ripgrep-style headings
with `LINE:match` lines; csl_read: `LINE:text`; csl_outline: symbols grouped
by file; csl_ls, csl_count, csl_doctor: one line per entry) and falls back to
`markdown-kv` for the rest. The full list is in docs/mcp.md under Response
formats.

**Repo:**
- `csl_repo_lookup(name?, component?, owner?, system?)` → `{matches: [{name, path, remote?, host?, component?, owner?, system?}], dropped?: [{name, path, remote?, host?, component?, owner?, system?, reason}]}`. Every field is a case-insensitive regex; at least one is required, and all set fields must match. `component`/`owner`/`system` match the repo's catalog descriptor (`metadata.name`/`spec.owner`/`spec.system`); a repo with no descriptor never matches them, so `owner=".*"` still excludes it. When `matches` is empty the handler also matches the query against what discovery dropped (`cfg.DiscoverReposReport()`), so `dropped` with a `reason` means a filter hid the checkout. Empty both means the repo isn't checked out locally, so don't guess a path.
- `csl_repo_info(name)` → `{matches: [{..., branch, dirty, modified_files, untracked_files, index_stale, indexed_at, action, error?}]}`. Reports git and index health; `action` is one of `ready`, `commit_or_stash`, `pull_recommended`, `needs_reindex`, or `error` when git ran past its bound (`error` says so, and the git fields are unknown). Call before creating branches or making changes.
- `csl_repo_health(all?)` → `{total, attention, repos: [{name, path, host?, branch?, dirty, modified_files, untracked_files, ahead, behind, has_upstream, action, error?}]}`. Fleet-wide git-health sweep: which checkouts hold uncommitted or unpushed work. `ahead`/`behind` compare against the last-fetched upstream (no network fetch). `action` is one of `commit_or_stash`, `diverged`, `push_recommended`, `pull_recommended`, `no_upstream`, `detached_head`, `error`, `ready`; default returns only repos needing attention, `all=true` for every repo. Use before a machine switch or as a hygiene sweep.
- `csl_repo_pull(name, force?)` → `{name, path, branch, updated, warning?, old_head?, new_head?}`. Runs `git pull --ff-only`; warns (and no-ops) on a dirty tree or detached HEAD unless `force=true`.
- `csl_repo_reindex(name)` → `{name, path, reindexed, duration}`. Blocking reindex of one repo. Holds the sync lock; while `csl sync` or the web refresh is writing, it returns an error with a retry hint.

**Search:**
- `csl_search(query, repo?, lang?, file?, output_mode?, context_lines?, limit?, offset?, case_sensitive?, docs?, response_format?)` → `{output_mode, files[]|lines[], total, truncated, total_available?, relaxed_query?, dropped_terms?, zero_result_hint?}`. Uses zoekt query syntax (see zoekt query pitfalls). Defaults: `limit` 50, `output_mode` files_with_matches; content mode caps at 300 lines per call. A malformed query (empty, only quotes, unbalanced quote) is refused with the fix. On zero results `zero_result_hint` carries the parsed query, repos covered, index age, `term_counts` (files per AND term, first six) and notes. When some terms match no file and others do, the search reruns once without them (first page only) and the results carry `relaxed_query` and `dropped_terms`. `docs` is the CLI's `--docs`: a left-out source goes in `note`, no source listed or `worktree` set is a tool error (`errDocsWorktree`, shared with csl_count).
- `csl_search_multi(queries[], response_format?)` → `{results: [{query, error?, <csl_search fields>, top_hit?, top_hit_error?}], truncated, note?}`. Runs up to 10 independent queries in one call. Each takes `csl_search`'s parameters except `offset`, plus `read_top_hit`. The call discovers repos and starts the daemon once, then runs the queries four at a time (errgroup); when that start fails, the whole call searches in-process (`lexical.Local`) instead of retrying the start per query. Every query follows `csl_search`'s own path (`newSearchRequest`, then `searchEnv.search`, which `handleSearch` calls too), so its entry carries the same `truncated`, `total_available`, `relaxed_query`, `dropped_terms` and `zero_result_hint`. A failing query fills only its own `error`, and so does a worker panic (recovered in the worker, since neither errgroup nor go-sdk recovers one). A query still queued when the call is cancelled does not start. `read_top_hit` inlines the first 60 lines of the top-ranked file (`readLines`, shared with `csl_read`), after the same `repopath.Resolve` guard `csl_read` applies. Content lines and top-hit lines share one 300-line budget per call (`maxContentLines`), split evenly with leftovers passed on (`shareLines`); a cut entry is marked truncated and `note` says so. A top hit with no budget left is dropped, and `top_hit_error` says to read it with `csl_read`. Results come back in input order; the text form puts each entry under `=== query N/M: <query>`.
- `csl_count(query, repo?, lang?, group_by?, docs?)` → `{total, groups[], note?}`. Same query syntax as `csl_search`; `group_by` is `repo` or `language`. `docs` keeps the count to the docs sources the way csl_search's `docs` does: `countDocs` refuses `worktree` before any setup, then `searchEnv.countDocs` takes the scope, notes and no-source refusal from `docsScope`.
- `csl_query_validate(query)` → `{valid, parsed?, error?, hint?, terms?, filters?}`. Parse-tree debug for zero-result or unexpected-result queries; `terms`/`filters` is the AND-term split the zero-result diagnosis works from, and the malformed shapes `csl_search` refuses come back as `valid: false` with the same fix.

**Ask:**
- `csl_ask(question, queries[], repo?, lang?, file?, max_files?, max_lines?, per_repo?, response_format?)` → `{answer, backend, model, corpus: {files: [{repo, path, lines}], matched, read, lines, chars, skipped?: [{repo, path, reason}], truncated}, relaxed?: [{query, relaxed_query, dropped_terms}], usage: {prompt_tokens, completion_tokens, cost_usd}, per_repo?: [{repo, answer?, error?, usage}]}`. The bulk reader: a hosted worker model (`internal/ask`, through `kit/llm` with the claude CLI allowed) reads the files the queries select and only its answer comes back. `queries` take csl_search's syntax and shape check, and a malformed one refuses the call. They run through `runSearchMulti` (one discovery, one daemon start, four at a time) in files mode, each with `limit` = `askSearchLimit` (500, the eval's search limit). A query the zero-result rerun relaxed keeps its files the way csl_search keeps them, and `relaxed` lists it. The corpus is the union in rank order, taking turns across queries (`ask.Union`) and deduped by repo and path. Each file is read whole through `repopath.Resolve` until `max_files` (20, max 100) files are in or `max_lines` (6000, max 20000) is spent. A file that can't go in (binary, missing, outside its repo, longer than the lines left) is skipped with a reason, and the next takes its place. Nothing more is read once a cap is reached or `maxSkipped` (50) files were refused. `matched` counts the deduped union and `read` the files sent. `truncated` is set when matched files were never considered or a query's search stopped at its limit. `Ask` loads the config once and resolves the worker once into an `ask.Worker`, which carries the backend name and model. Its factory builds one backend per call, because kit/llm fixes the observer that prices a call when it builds the backend. Refusals run in this order, and none calls the worker: request checks, then worker resolution, then zero files or an empty corpus. A missing backend names what to set (`llm.ErrNoBackend`), and zero files carries each query's zero-result hint. `per_repo` runs one call per repo, four at a time, and joins the answers under `## org/repo` in repo rank order with no merge call. A failed repo carries `error`, and the call fails only when every repo failed. `cost_usd` is the list price from `ask.CostUSD` (zero for an unknown model). Text form: the answer, a blank line, then `corpus: N files, L lines[, S skipped][, truncated]; <backend>/<model>; $0.000`, followed by `; relaxed: <query> -> <relaxed_query>` for each relaxed query. It is alwaysLoad when a worker resolves (see above). Its description opens with when to pick it over csl_read or Read: a file of `AskMinLines` (300) lines or more, or several files, when only the answer is needed. belt's read-size hint fires at the same length (`readSizeMinLines`), so the two move together. Tests swap `newAskWorker` for a fake, so no test spends a model call.

**Semantic and hybrid:**
- `csl_semantic_search(query, repo?, lang?, k?, expand?)` → `{available, hits[]?, note?}`. Meaning-based search over vector embeddings; `hits[]` carries `{repo, path, lang?, kind?, start_line, end_line, score, snippet?}`. `repo` here is a case-sensitive substring, not a regex, unlike every other repo param. Returns `available=false` with a `note` when the semantic index isn't built (`csl index --semantic-all`).
- `csl_hybrid_search(query, repo?, lang?, limit?, rrf_k?, expand?)` → `{semantic_available, hits[]?, note?}`. Lexical + semantic fused by RRF; `hits[]` carries both lexical (`lex_rank`, `lex_line`, `lex_text`) and semantic (`sem_rank`, `sem_start`, `sem_end`, `sem_score`, `snippet`) evidence per file. Degrades to lexical-only when semantic is unavailable.

- `csl_docs_search(query, limit?, repo?, path?, response_format?)` → `{available, files: [{repo, path, score, sections: [{heading?, start_line, end_line, score, snippet?}]}]?, note?}`. Registered only when `cfg.DocsEnabled()`. Semantic only, no lexical fusion, and in process (`mcpserver.DocsSearch` loads the configured stores per call; the daemon does not hold them). Only stores built with the configured model, width and chunker are searched; the rest are named in `note`. Before it ranks, `DocsSearch` passes a `semantic.DocsRefresh` (Prepare `emb.CheckModel`, a fresh model file hash under a pin, since the vectors it saves stay as a build's do; Lock `syncer.Lock` on the lexical index dir) that brings those stores up to date, see `docs-index/` under Data model; files the store still lacks go in `note` as `docsChangedNote`. It keeps `ReadOnlyHint`, as `csl_search` does while it builds a worktree's index: the refresh writes only csl's own index, nothing a build would not, and two calls at once are safe, so `parallelCallsNote` names only the two repo writers (`TestInstructionsNameEveryWriteTool`). Hits collapse per file: files rank by their best section and keep up to three sections, each with a heading trail and snippet read from the checkout (`semantic.SearchDocs`). `repo` is a case-insensitive regex, `path` a folder or one file, matched like a source's paths. `available=false` with a note when nothing is built.

**Read and info:**
- `csl_read(repo, file, start_line?, end_line?)` → `{repo, path, lines[], total_lines, truncated}`. Reads a file by repo name and relative path; caps output at 500 lines unless the caller sets a range. A capped read sets `truncated`, and its text form closes with `readTruncatedNote`: page on with `start_line`/`end_line`, or a csl_ask call ready to copy (`askFileCall`). The call's `f:` query and `repo` are the file's path and repo, escaped and anchored by belt's quoting rule. It adds `max_lines`, rounded up to a hundred, when the file runs past csl_ask's default of 6000 lines. Over the 20000 ceiling the note pages only, since csl_ask reads a file whole or skips it. The limits and that sizing live in `kit/cslask` (`MaxLines`), which belt's large-read guard and read-size hint use for the calls they hand over. A csl_search_multi top hit prints the same text form but closes with `truncated: read the rest with csl_read`, since that tool takes no range. The description names csl_ask too, so a model sees the alternative before it reads a file of 300 lines or more whole.
- `csl_show_file(repo, file, start_line?, end_line?, no_open?)` → `{url, repo, file, local_path, opened, warning?}`. Shows a file section to the USER: builds a `/file` deep link into the csl web UI and opens it in the browser (`no_open=true` to just get the URL). The page renders the section like a search match with expand-to-full-file and copy-path controls, reading live from disk — `csl web` must be running. For reading content yourself, use `csl_read`.
- `csl_ls(repo, path?, glob?, recursive?)` → `{repo, path, entries[], total, truncated, total_available?}`. Lists files/dirs in a repo (glob matches base names; `recursive` returns files only, no dirs); caps at 500 entries.
- `csl_outline(repo, path?, kinds?, limit?, include_tests?, max_files?)` → `{repo, path, files_scanned, symbols_total, symbols_skipped?, truncated, files_capped?, symbols: [{name, kind, parent?, file, line, refs}]}`. The repo's (or one directory's) definitions ranked by `refs`, then kind (types before callables before members), then name. `path` narrows the definitions only; references always count across the whole repo, so a package's public API ranks by repo-wide use. `refs` is the number of other files holding the name as a whole identifier, counted in one tokenizing pass over the repo (never a search per symbol). Two adjustments keep common names from crowding the top. A Go name starting lowercase is package-private, so it counts only files in its own directory. A name defined in several files with the same group of kind (types, callables, or members) shares its mentions evenly among them. So a `New` defined in twelve packages splits twelve ways while a type defined once keeps every mention. Names shorter than three characters get 0. Fields, enumerators, and markdown headings are out unless `kinds` names them (`symbols_skipped` counts them); test files are out of both sides unless `include_tests`. Reads the working tree through the indexer's walk (`search.WalkRepo`, the one home of the skip rules), so it needs no index; `max_files` (20000) stops a huge walk and sets `files_capped`. `limit` defaults to 100 and caps at 500. The text form groups symbols by file in rank order, `LINE kind name (parent)  refs=N`, the same text `csl outline` prints (`internal/outline`).
- `csl_doctor()` → `{ok, checks: [{name, status, detail?}]}`. Runs the same checks as `csl doctor` (config, repos discovered, state file, index freshness, shard integrity, search server, catalog descriptors, the csl_ask worker, the docs model pin, web reachability and version skew). It returns them as JSON, for a client that can call a tool but has no shell. A machine with no config file reports `config-loads` as `skipped` with the path to create in `detail`: a pass with something to say, not a failure. Read-only: never repairs. Distinct from `csl_repo_health`, which is about the indexed repos rather than csl itself.
- `csl_index_info()` → `{repos_indexed, dirty_repos, shards, corrupt_shards, index_size_bytes, newest_indexed_at?, oldest_indexed_at?, daemon_running, semantic: {built, stores, chunks, model_present}, docs?: {enabled, model, sources, repos?, built, chunks, changed?: [{repo, files}], note?, model_check?: {pinned?, seen?, seen_by?, state, detail?}}}`. `docs` is present whenever the config loads. Disabled, it carries the configured `repos` and a `note` on how to turn it on, and reads no store and calls no model; enabled, `built` counts the sources whose store matches the configured model and pin, `changed` lists the built sources with files changed since the build (`DocsSourceStatus.Changed`), and `model_check` is the pin check (not fresh, 2 s limit; with no pin, state `off` and the name's digest). Index-wide health in one call; reads state from disk and pings the daemon (no repo scan, sub-second). With the docs index enabled it also hashes the docs sources' tracked markdown for `changed`, tens of milliseconds; disabled, it reads none.

## Shared UI: webkit

The chrome (header, theme toggle, font/size/fixation controls) comes from
**`github.com/mad01/thismoon/webkit`**, the in-module package at the repo root
(`webkit/`) that embeds compiled TypeScript/CSS web components. csl compiles
against the webkit committed beside it; there is no version pin. Do NOT re-add
palette, topbar, or theme CSS locally; those live in webkit only.

### How webkit is mounted

```go
import "github.com/mad01/thismoon/webkit"
webkit.Mount(mux) // registers GET /webkit/ (webkit.css, webkit.js, boot.js, version)
```

The FOUC guard is the extracted `/webkit/boot.js`, loaded before the
stylesheet and before `webkit.js`:

```html
<head>
  <script src="/webkit/boot.js"></script>
  <link href="/webkit/webkit.css" rel="stylesheet">
</head>
```

### Header markup (csl)

`index.html` uses:

```html
<wk-header brand="csl·search">
  <a data-nav class="active" href="/">Search</a>
  <a data-nav href="/health">Health</a>
  <a data-nav href="/refresh">Refresh</a>
  <a data-nav href="/webkit/themes">Themes</a>
</wk-header>
```

The health, refresh, and file pages (`health.html`, `refresh.html`,
`file.html`) carry the same header with the matching link marked `active`;
page-specific logic lives in `static/health.js` / `static/file.js`, with the
clipboard helpers shared via `static/common.js`. The Themes link opens the
palette picker webkit serves at `/webkit/themes`; every web service that
mounts webkit links it from its header, since the browser stores the choice
per origin.

`webkit.js` injects the full control set (font · fixation · size ± · reload · theme)
automatically; don't add those controls manually.

### Per-repo changes

- Header markup lives in `internal/web/assets/index.html`.
- webkit components csl uses:
  - `<wk-header brand="csl·search">` with `[data-nav]` Search, Health,
    Refresh, and Themes links
  - `<wk-page-header>`, `<wk-title>`, `<wk-subtitle>` for the hero block
  - `<wk-search>` with a leading `<svg>` icon for the main query input
  - `<wk-seg>` for the Lexical / Semantic / Hybrid search-kind toggle and, separately, the Files / Matches view toggle
  - `<wk-badge variant="filter" [active]>` for active filter pills
  - `<wk-table>` for tabular result views
- csl-bespoke CSS (kept in `internal/web/assets/static/app.css`, not part of
  webkit): result rendering (`.repo-group`, `.file-group`, `.line`, `.match`),
  result quick filters (`.result-facets`, `.facet-count`), status row with
  view toggle (`.status-row`, `.status`), and pagination (`.load-more`). It
  also covers the landing-page example guide shown in the empty state
  (`#examples`, `.ex-section`, `.ex-q`, `.qhl`; data and render logic in
  `app.js`). The same file holds the zoekt query syntax highlighting on both
  the search input overlay and the example queries (`.search-box`,
  `.search-hl`, `.qhl`, `.t-*` token classes; tokenizer in `app.js`). Every
  colour there is a palette role (`--blue`, `--red`, `--green`, `--amber`,
  `--purple` for the tokens, `--ra-highlight` for a match), never a literal,
  so the page follows the family and mode the reader picked.
- Theme changes fire `document` event `wk-themechange` with `detail.theme`. Listen there (not an `onThemeChange` callback) if a page needs to redraw when the theme flips.
- `[data-nav]` children of `<wk-header>` become nav links; `[data-extra]`
  children become app-specific buttons in the controls area.

### Version check

`GET /version` on csl's own HTTP service returns the four-key build metadata
object (`version`, `commit`, `tag`, `build_time`, every key present and `""`
when unknown) from `github.com/mad01/thismoon/buildinfo`, the consumer contract
every webkit-mounted tool implements (`internal/web/server.go` wires
`s.info.Handler()`). It is separate from `GET /webkit/version`, which reports
the embedded webkit asset hash and is what `webkit.js` polls every ~5s to
auto-reload on a CSS/JS change.

## Gotchas

- **`app.js` no longer owns theme.** `webkit.js` + `<wk-header>` handle theme
  toggling and persistence entirely; `app.js` shouldn't duplicate that logic.
- The MCP server (`csl mcp`) is registered in
  the consuming repo's agent-sync `servers.json` (worked example: `examples/dotfiles/recipes/agent-config/`) with `recipes/csl/csl-env.sh mcp` as its command. An MCP host passes no login-shell env, so the launcher pulls exactly `llm.ProviderEnv` from the secrets file for csl_ask's worker; `internal/cli/env_script_test.go` keeps its list in step with kit/llm. The MCP host spawns it per session; the
  web UI is `csl web --port 7424` (the `csl-web` t-man agent). There is no `csl serve`:
  `--serve` is a flag on `csl search` that runs the search daemon in the foreground.
- **Every git csl runs in a checkout goes through `gitcmd.Command`.** csl
  runs git in every checkout it indexes, on each search, sync and repo
  tool. A checkout's own `.git/config` can name programs for git to start.
  `gitcmd` puts `-c core.fsmonitor=false -c core.hooksPath=/dev/null
  -c protocol.ext.allow=never` on each command line, where they beat the
  checkout's config, plus `-c hook.<event>.enabled=false` for
  `post-index-change`, `post-merge`, `reference-transaction` and
  `pre-auto-gc`. Those shut hooks defined in config
  (`hook.<name>.command`), which `core.hooksPath` does not reach.
  Known gap: git 2.54.x has those hooks but not this switch (git 2.55), so
  there a status or a pull csl runs still starts them. The four
  are every event a status or a pull fires (`TestConfigHooksStartNothing`);
  a new git command csl runs gets its events checked the same way.
  `gitcmd` also adds `GIT_NO_LAZY_FETCH=1` to git's environment, so a
  read that needs an object a partial clone lacks fails instead of
  fetching it with the upload-pack or ssh command the checkout's own
  config names (`TestReadsFetchNoMissingObject`); a caller never replaces
  `cmd.Env`. A pull of a partial clone fails the same way when its
  checkout needs a blob the clone lacks.
  `csl_repo_pull` runs the sync's own pull
  (`syncer.PullOnce`), with the same overrides and `pullTimeout`. A new git
  call goes through `gitcmd` too; only the test fixtures that build repos
  call git directly. The overrides do not cover filter drivers
  (`filter.<driver>.clean` runs on a status of a file whose stat data
  changed), nor what a pull reads from the checkout's config to reach the
  remote; a pull refuses a repo whose own config sets them (next bullet).
- **A pull refuses a repo whose own config names a program for it.**
  `ownConfigRefusal` (`internal/syncer/pull_refuse.go`) reads the
  checkout's local and worktree config through `gitcmd`, bounded at 10 s.
  A sync runs it once per repo, before the status that comes ahead of the
  pull, a dry run included (`pullRepo`); `syncer.PullOnce`, which
  `csl_repo_pull` runs, runs it before the pull. It fails the repo with a
  message naming the key when it sets `core.sshCommand`, `core.gitProxy`,
  `core.askPass`, `core.alternateRefsCommand`, a non-empty
  `credential.helper` or `credential.<url>.helper`,
  `remote.<name>.uploadpack`, `filter.<driver>.smudge`, `.clean` or
  `.process`, `gpg.program` or `gpg.<format>.program`, a `!`
  `submodule.<name>.update`, or an alias for `remote-*` or
  `credential-*` (git runs those names for a remote or credential
  helper). A hook defined in config does not refuse, since gitcmd shuts
  it. A read that fails or times out refuses too. A `-c`
  override would shut the user's global setting as well, so global and
  system scope never refuse, and the fix is to move the setting there.
  The pull passes `--no-recurse-submodules`, since a submodule fetch reads
  the submodule's own config, which the check does not see. A new key
  goes in `namesPullProgram` only with a test showing a pull runs it.
  Known gap: the status csl runs to index a repo has no such check, so a
  clean filter in a checkout's own config still runs there. That status is
  `search.Fingerprint` and `search.DirtyInfo`, and `csl_repo_pull` reads it
  before its pull.
- **`csl hooks install` is deprecated.** suspenders now owns post-merge git
  hooks; don't reintroduce csl-managed hooks in a repo. See Commands.
- **Runtime debugging lives in `operating.md`** (embedded in the binary,
  printed by `csl docs`): search-server fallback behavior, empty-result
  triage, stale-index detection, semantic availability, version-skew checks.
  Keep those facts there, not here.
- **Ollama model lifecycle.** Bulk semantic index runs unload the embedding
  model when they finish; interactive queries keep it warm for 20 minutes.
  Pull it with `ollama pull unclemusclez/jina-embeddings-v2-base-code:f16`
  (the default; per-machine config may point elsewhere).
- **Version probe.** `GET /version` and `csl version -o json` both return the
  shared four-key build metadata object (`version`, `commit`, `tag`,
  `build_time`, every key present and `""` when unknown) from
  `github.com/mad01/thismoon/buildinfo`, the cross-tool convention `ralph` and
  `status` use to probe the build a sibling tool is running. Plain
  `csl version` stays a bare token. Distinct from `GET /webkit/version` (see
  Shared UI: webkit above), which reports the embedded webkit asset hash.

## See also

- Recipe: `recipes/csl/recipe.toml` (this repo)
- Shared UI package: `webkit/` at the repo root
- Deep-dive docs (not part of this pass): `docs/architecture.md`, `docs/mcp.md`, `docs/cli.md`, `docs/configuration.md`, `docs/getting-started.md`, `docs/semantic.md`, `docs/web.md`, `docs/hooks.md`
- MCP registration: the consuming repo's agent-sync `servers.json`
  (entry `csl`, command `recipes/csl/csl-env.sh mcp` in the sources cache; worked example `examples/dotfiles/recipes/agent-config/`), machine-private wiring (docs/adr/0006)
- Route: the consuming repo's `recipes/d-man/routes.toml` overlay
  (`csl` → `csl.this`; docs/adr/0006), machine-private wiring
