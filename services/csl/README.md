# csl

Local code search over your git checkouts. A CLI, a localhost web UI, and an MCP stdio server for Claude Code, all backed by [zoekt](https://github.com/sourcegraph/zoekt). For people who want fast cross-repo `grep`, and for agents that need to search, resolve repo paths, and read files without shelling out.

`csl` walks the directories you configure, indexes every git repo it finds, and searches them with zoekt's trigram index. You get `grep`-like queries across dozens of checkouts in milliseconds, without shipping your code to a cloud service. A short-lived search daemon spawns on demand from the same binary, keeps zoekt shards mmap'd across queries, and exits after ten minutes of idleness. There is no server to manage separately.

## How it works

The CLI, `csl mcp`, `csl web`, and the search daemon share the same internal search/index code. A query first tries the daemon over a Unix socket (auto-started if not running); if that fails, it falls back to opening the zoekt shards in-process. Index freshness is tracked per repo by a fingerprint of `HEAD` + branch + `git status`; `csl sync`, `csl index` and the `csl web` refresh rebuild the repos whose fingerprint moved, and a query answers from the last build. `csl hybrid` / `csl_hybrid_search` add a second backend (vector embeddings over the same repos, searched by meaning) and fuse it with the lexical results by Reciprocal Rank Fusion.

## Install

Prebuilt darwin/arm64 tarballs ship on each [`csl/vX.Y.Z` release](https://github.com/mad01/thismoon/releases) with `checksums.txt` and a cosign keyless bundle; verification steps are in `docs/RELEASING.md`. With mise, which needs a tool alias because every thismoon component releases from this one repository:

```sh
mise tool-alias set csl github:mad01/thismoon
mise use -g "csl[version_prefix=csl/]"
```

The tarball and the mise install carry a binary with the tree-sitter grammars compiled in, so neither needs Go or a C toolchain.

Building from source needs the Go toolchain pinned in the repo's `go.mod` (1.27.4) and the Xcode Command Line Tools, because code chunking compiles tree-sitter grammars via cgo with no build-tag opt-out. That is also why `go install .../csl@latest` isn't a supported install path:

```sh
git clone https://github.com/mad01/thismoon.git
cd thismoon/services/csl
make install   # builds with version embedded, copies to ~/code/bin/csl, codesigns
```

`git` must be on `PATH` either way. Semantic search needs a running [Ollama](https://ollama.com) with the embedding model pulled (`ollama pull unclemusclez/jina-embeddings-v2-base-code:f16`); lexical search works without it.

Verify:

```sh
csl version
```

The walkthrough from install to configured index to MCP server to a supervised web UI is [docs/getting-started.md](docs/getting-started.md).

## Configuration

csl runs without a config file. `csl web`, `csl repo --list`, and `csl doctor` all work on a fresh machine and tell you which file to create. To index anything, create `config.yaml` in the config directory (`$XDG_CONFIG_HOME/csl`, or `~/.config/csl` when that variable is unset). It lists the directories that contain your git checkouts (`--config` or `CSL_CONFIG` point csl at a different file, and `csl config` always prints the one in effect):

```yaml
dirs:
  - ~/code/src/github.com
  - ~/workspace

# Optional allowlist of git remote hosts. When set, repos with a
# non-matching host and repos with no remote are dropped from the index
# (`csl repo --list --skipped` shows which, and why), so leave it out
# until another search tool covers part of your checkouts. The host is the literal text of the remote URL:
# a checkout cloned as git@gh-work:org/repo.git has host gh-work, not the
# hostname your SSH config resolves it to.
# index:
#   hosts:
#     - github.com
#     - git.example.com
#   allow_hidden_dirs:        # hidden directories to index beyond .github and
#     - .circleci             # .claude; only git-tracked files under them count

# Repos to skip during `csl sync` / indexing: matched by absolute
# path or org/repo name.
hooks:
  post_merge:
    exclude:
      - ~/workspace/large-monorepo

sync:
  concurrency: 8       # parallel `csl sync` pull workers (default 8)

semantic:
  enabled: false   # load the semantic index + embedder in the daemon
  sync: false      # also re-embed changed repos on `csl sync` (best-effort)
  # ollama_url: http://localhost:11434   # Ollama server for embeddings
  # embed_model: unclemusclez/jina-embeddings-v2-base-code:f16    # embedding model (must be pulled)
  # dim: 768                             # its vector dimensionality

daemon:
  idle_timeout_minutes: 10   # how long the search daemon stays alive when idle
```

`csl` walks each directory concurrently and records every directory whose immediate child is `.git`; it doesn't descend into nested repos once it finds a `.git`. When `index.hosts` is set, only repos whose origin remote matches a listed host are indexed; use this to avoid indexing repos covered by another search tool. `csl repo --list` shows what survived discovery, `csl repo --list --skipped` shows what was dropped and why, and `csl repo --json` adds each repo's `remote` and `host`; the checklist for a repo that should be there and isn't is in [docs/getting-started.md](docs/getting-started.md#3-check-what-csl-discovered).

Discovery also reads a Backstage-shaped catalog descriptor from each repo's root (`catalog-info.yaml`, `service-info.yaml`, or a `.csl-catalog.yaml` pointer for a non-standard layout). So `csl repo` and `csl_repo_lookup` can find repos by who owns them, not just by name. `csl repo --json` adds `component`, `owner`, and `system` when a repo carries one; `--component`/`--owner`/`--system` filter on them. See [configuration](docs/configuration.md) for the file formats.

`hooks.post_merge.enabled` also gates the deprecated `csl hooks install` (see Usage); leave it unset unless you're deliberately using the legacy hook installer.

Moving the web UI off port 7424 for good takes `CSL_PORT` in the environment, or a `web.base_url` in the config file, not just `csl web --port`. The flag binds one process, while the MCP server builds `csl_show_file` links from a different one and can only see those two settings. Full reference: [config.md](config.md).

## Usage

```sh
csl repo --list                          # list every indexed repo
csl repo --list --skipped                # repos discovery dropped, with the reason
csl repo --list --system thismoon        # repos in the thismoon catalog system
csl repo --list --owner platform         # repos the platform team owns
csl search "func Walk"                   # search all indexed repos
csl search "TODO" --repo myrepo          # filter by repo name (case-insensitive)
csl search "fmt\.Errorf" --lang go --output-mode content -C 3
csl search "TODO" --worktree ~/.worktrees/myrepo/my-branch  # one linked worktree
csl search "retention" --docs            # the configured docs sources, by word (no model)
csl hybrid "retry failed HTTP requests"  # fuse lexical + semantic (RRF)
csl semantic "where do we retry failed requests"  # meaning-based search
csl semantic docs "what is our rule for retries"  # the configured docs sources, by meaning
csl count "TODO" --group-by repo         # cross-repo tally
csl count "TODO" --group-by repo --names # every repo that matches, one per line
csl ask "how is backoff computed" -q 'backoff' --lang go  # a worker model reads the files
csl sync                                 # pull every repo (ff-only), reindex what changed
csl doctor                               # check index + daemon health
csl config                               # which config file is read, and the settings in effect
```

An empty `csl search` explains itself on stderr with the same zero-result hint the `csl_search` tool returns. The hint shows how zoekt parsed the query, how many files each AND term matches on its own, and the repos and index age it covered. When some AND terms match no file and others do, it reruns once without them and names the dropped terms above the results. `--json` carries the same facts as `zero_result_hint`, `relaxed_query`, and `dropped_terms` beside `matches`. A query that is empty, only quotes, or has an unbalanced quote fails with the fix. There is no `--offset`: raise `--limit` and slice with a pipe such as `| sed -n '51,100p'`.

`--docs` keeps a search to the markdown of the docs sources listed under `semantic.docs.sources`, the files the docs index holds, found by word. It needs no embedding model, so it works on a machine that keeps the docs index off. `csl count --docs` counts in the same files, and `csl_search` and `csl_count` take the same switch as `docs`.

A linked git worktree is not in the main index, which holds each repo's main checkout. Pass `--worktree <path>` to `csl search`, `count`, `read`, `outline` or `ask` (`--worktree .` for the one you are in). The command then covers that worktree alone, from an index of its own, built on first use and rebuilt whole when the worktree's files change. Results name the repo `org/repo@branch`. The working directory narrows nothing on its own, so a fleet-wide search run from a worktree still covers the fleet. The one exception is a `--repo` that selects only the worktree's repo, which answers from the worktree and says so on stderr; `--no-worktree` keeps it on the main index. The MCP tools take the same thing as a `worktree` parameter. At most 16 worktree indexes stay on disk, the least recently used going first.

`csl search` and `csl count` build the repos in their scope the index never held before they answer. The MCP tools and the web search never build: they answer from what the index holds and name the repos they left out, which `csl index`, `csl sync` or the `csl web` refresh builds. A search does not build a repo with no commits and the tools do not name it until its first commit, since git cannot fingerprint it. The same holds for a repo git refuses to read, such as a clone another user owns: the first search names it once, `csl index --status` shows it as `git-refused`, and `csl index` records it once git can read it. The daemon serves subsequent searches and returns them in hundreds of milliseconds. Semantic and hybrid search need `csl index --semantic-all` run once first, with Ollama running and the embedding model pulled (`ollama pull unclemusclez/jina-embeddings-v2-base-code:f16`).

`csl index` and `csl sync` report their status to terminals that implement the Program Status Protocol (OSC 7501), so an unfocused tab still shows whether the run is going, done, or failed.

`csl hooks install` (legacy per-repo post-merge hook installer) is deprecated: suspenders now owns git hooks; see Configuration.

For a browser UI instead of the CLI:

```sh
csl web --port 7424     # serve the search UI on http://localhost:7424 (loopback only; csl.this with d-man)
```

A localhost web UI over the same index: a search box (lexical/semantic/hybrid) with example queries, an Examples tab with more, and results grouped by repo and file. Each hit links to the file on its git host and can be expanded inline. The web process is also the only long-lived part of csl. While it runs it pulls and reindexes every repo on a 15-minute loop (`refresh` in the config), serves the `/refresh` page, and backs the `csl_show_file` links the MCP server hands to the user. To keep it running, register it with a process manager such as t-man, giving the command as an absolute path: `t-man add --name csl-web -- "$HOME/.local/share/mise/shims/csl" web --port 7424` for a mise install. [docs/getting-started.md](docs/getting-started.md#8-optional-the-web-ui-as-a-background-service) explains the path choice.

## Endpoints

A JSON API backs the web UI and you can call it directly (`127.0.0.1` only). It refuses what a web page could send: a `Host` other than `localhost`, `127.0.0.1` or `[::1]` with the web port is a 403, and so is a POST from another origin. curl and the UI, also through d-man as `http://csl.this/`, pass:

```sh
curl 'http://localhost:7424/api/search?q=func%20Walk&mode=files_with_matches'
curl 'http://localhost:7424/api/semantic_search?q=retry%20failed%20requests'
curl 'http://localhost:7424/api/hybrid_search?q=retry%20failed%20requests'
curl 'http://localhost:7424/api/read?repo=thismoon&file=internal/cli/root.go&start=1&end=20'
curl 'http://localhost:7424/api/repos'
curl 'http://localhost:7424/healthz'
curl 'http://localhost:7424/version'
```

## MCP

```sh
claude mcp add --scope user csl -- csl mcp
claude mcp list   # expect: csl: csl mcp - ✓ Connected
```

`--scope user` makes the server available in every project; without it Claude Code registers csl for the current directory only. The registration stores the bare command name, so `csl` must be on the PATH of whatever launches Claude Code. A mise user who starts Claude Code from the Dock should register `"$HOME/.local/share/mise/shims/csl" mcp` instead. The ralph recipe does not register the server, because which agents run on a machine is machine-private wiring. Run the command above once, or ship it from your own companion recipe (`docs/adr/0006` at the repo root, worked example under `examples/dotfiles/recipes/agent-config/`, applied by agent-sync). Nothing needs to be running first, since the search daemon auto-starts on the first query and idles out on its own (see How it works). What does need to exist is `dirs` in the config file (see Configuration). Without at least one directory to walk, there's nothing to index. If a tool call comes back empty or erroring, run `csl doctor`.

The MCP server exposes nineteen `csl_*` tools:

- Repo: `csl_repo_lookup`, `csl_repo_info`, `csl_repo_health`, `csl_repo_pull`, `csl_repo_reindex`
- Search: `csl_search`, `csl_search_multi` (up to ten independent queries in one call), `csl_count`, `csl_query_validate`
- Ask: `csl_ask` (a question over the files up to ten queries select, answered by a hosted worker model so the files stay out of the agent's context)
- Semantic and hybrid: `csl_semantic_search`, `csl_hybrid_search`
- Docs: `csl_docs_search` (the markdown of the repos and folders listed as docs sources, by meaning); `csl_search` with `docs` searches the same files by word, with no model
- Read and info: `csl_read`, `csl_ls`, `csl_outline` (a repo's definitions ranked by cross-file references), `csl_show_file`, `csl_index_info`
- Diagnosis: `csl_doctor`, the `csl doctor` checks as JSON, for a client with no shell

The two semantic tools are registered only when `semantic.enabled` is true in `config.yaml`, and `csl_docs_search` only when `semantic.docs.enabled` is true (it is off by default) and `semantic.docs.sources` lists a source; with all three off, `csl mcp` exposes the other sixteen.

`csl_ask` and `csl ask` need a worker model and spend a model call per question; the footer of each answer gives the list price. The worker is a LiteLLM proxy when `LITELLM_BASE_URL` is set, else the `claude` CLI when it is on `PATH` (signed in, no key needed), else OpenRouter when `OPENROUTER_API_KEY` is set. `ask.backend`, `ask.model` and `ask.effort` in the config file override the choice ([config.md](config.md)), and `csl doctor` names the worker that resolves. An MCP host starts the server without a login shell's environment. To reach LiteLLM or OpenRouter from there, register `recipes/csl/csl-env.sh mcp` as the command: it pulls exactly those variables from a secrets file and execs csl.

See [docs/mcp.md](docs/mcp.md) for the per-tool reference (inputs, return shape, defaults). Every tool takes a `response_format` parameter, `text` by default and `json` for the structured object; the other formats and the precedence rule are in the same document under Response formats.

To skip the per-call permission prompt, add `"mcp__csl__*"` to `permissions.allow` in `~/.claude/settings.json`. If [belt](../../tools/belt/README.md) is registered as well, its `prefer-csl` hint answers a multi-file `grep` or `find` inside an indexed repo with the equivalent `csl search` command, and the `csl_search` call after it. So the agent gets steered from both sides (`hints.prefer-csl.enabled`, on by default; details in `tools/belt/docs/hooks.md`).

### Add this to your CLAUDE.md

Registering the MCP server makes the tools available, but Claude will still reach for `find`, `ls`, `Glob`, or raw `grep` by default. The csl rules fragment, [claude-md.md](claude-md.md), tells it when to use csl and in which form. The MCP tools serve answers that fit in one call, and the CLI through Bash serves fleet-wide searches and anything that would page. Import it from `~/.claude/CLAUDE.md` or a project `CLAUDE.md` with an `@path` line, or append it with `csl docs --claude-md >> ~/.claude/CLAUDE.md`. The ralph recipe links it to `~/.claude/CLAUDE.csl.md`, so a machine it provisions needs only `@~/.claude/CLAUDE.csl.md` in its global file. Tests check the fragment against the tools `csl mcp` registers and the commands and flags the CLI defines. Another test checks that the excerpt below is a verbatim part of it, so edit the fragment, not the excerpt. A machine with csl on PATH but no MCP server registered gets the CLI-only form instead, `csl docs --claude-md --cli` ([claude-md-cli.md](claude-md-cli.md)): the same rules, query syntax and worked fleet questions with every call as a shell command and no tool named. Its CLI and query-syntax sections are copied byte for byte from the full fragment, and a test keeps them that way.

```markdown
### MCP tools or CLI: pick by the size of the answer

Both forms read the same index and take the same query language.

- **MCP tools for answers that fit in one call**: repo lookups, file reads, `csl_outline` and counts. A search belongs here too when its whole result fits one response, such as a definition, a handful of files or a few hundred lines.
- **The CLI through Bash for everything bigger**: fleet-wide searches, ranking across many candidates, and any result that would need a second page or spill to a file. Give `csl search` a `--limit` high enough for the whole result and aggregate in the shell pipe (`cut`, `awk`, `sort | uniq -c`), so only the summary reaches the context.
- **Don't page `csl_search` with `offset` when the CLI is on PATH.** Each MCP result is capped, and the pages pile up in context. When a first page comes back `truncated`, rerun the query as a CLI pipe.
- **CLI only** (`csl` on PATH, no `mcp__csl__*` tools): run every csl call through Bash.
- **MCP only** (`mcp__csl__*` tools, no `csl` on PATH): paging with `offset` is then the only way past the cap. Keep it to a few pages, and say in the answer that a count built from them is partial.
- **Neither**: say that csl is not available and fall back to `rg` with narrow globs. Prefer `rg --files -g <glob>` over `find`, and scope every search to the smallest directory that can hold the answer.
- **A CLI miss explains itself on stderr.** Stdout prints `no matches`, and stderr prints the parsed query, the repos searched, the index age and the files each AND term matches alone. A malformed query, such as a lone quote, exits 1 with the fix.
- **The CLI drops a term that matches nothing, once.** When some AND terms match no file and others do, `csl search` reruns without them and marks the rerun with a `relaxed:` line on stderr.
- **`--repo` on the CLI is a case-insensitive regex**, the same match as the MCP `repo` parameter.
```

## Where things live

`config.yaml` lives in the config directory (see Configuration). Everything csl writes lives in the state directory (`$XDG_STATE_HOME/csl`, or `~/.local/state/csl` when that variable is unset):

- `search-index/`: lexical index (`state.json` per-repo fingerprint/branch/dirty/indexed-at, plus `<shard-hash>.zoekt` shard files).
- `worktree-index/`: one throwaway index per linked worktree a search named, removed once the worktree is gone or when it is the least recently used past 16.
- `semantic-index/`: per-repo vector stores (embeddings come from Ollama; no model files live here).
- `docs-index/`: the docs index, one vector store per configured docs source.
- `search-daemon.sock`, `search-daemon.pid`, `search-daemon.log`: the search daemon's socket, PID file, and rotated log.
- `reindex.queue`: repo paths queued by the suspenders `csl-reindex` post-merge hook; drained by `csl sync` / `csl index --drain`.

An install made before config and state were split keeps using `~/.config/csl` for both: when that directory holds a `search-index/` it stays the state directory, whatever `XDG_STATE_HOME` says, so upgrading moves nothing and re-indexes nothing.

`make install` puts the binary at `~/code/bin/csl`; `make install PREFIX=/somewhere/else` puts it there instead.

## Use as a Go package

`github.com/mad01/thismoon/services/csl/engine` is csl's lexical search as a library. You name the index directory and the repos; it reads no csl config or state. Its exported API only grows, and nothing in it changes or goes away (see `docs/adr/0064` at the repository root).

```go
eng, err := engine.Open(engine.Options{
	IndexDir: "/abs/path/to/index",
	Repos:    []engine.Repo{{Name: "acme/app", Path: "/abs/path/to/app"}},
})
if err != nil {
	return err
}
if err := eng.Index(ctx); err != nil {
	return err
}
matches, err := eng.Search(ctx, engine.SearchRequest{Query: "func main", File: `\.go$`})
```

`Search` takes the query language the CLI takes. `Count` counts matches, by repo or by language. `Read` returns a range of lines of a file. Search and Count match only in the repos you named, so the index directory can be shared. Index writes shards into it and never deletes one.

Your program needs cgo (the tree-sitter grammars are C), the `git` binary on `PATH`, and macOS or Linux. zoekt and the indexer log to stderr through Go's default `log` and `log/slog` loggers; set those to change it. Semantic search, `csl ask` and the outline are not part of the package.

## Develop

```sh
make build    # ./csl binary (fetches native ONNX/tokenizer libs first, macOS arm64)
make test     # go test -timeout 120s ./... (unit tests use a fake embedder, no native libs needed)
make lint     # golangci-lint run ./...
```

Further docs:

- [Getting started](docs/getting-started.md): install with mise, configure, check discovery, first search, MCP server, web UI under t-man.
- [Configuration](docs/configuration.md): config file, paths, environment.
- [CLI reference](docs/cli.md): every subcommand and flag.
- [Web UI](docs/web.md): `csl web` browser UI and JSON API.
- [Semantic search](docs/semantic.md): lexical vs semantic, the vector index, embedding models, the docs index.
- [Hooks](docs/hooks.md): the deprecated post-merge hook installer and the suspenders migration path.
- [MCP server reference](docs/mcp.md): `csl mcp` tool reference for Claude Code.
- [Architecture](docs/architecture.md): how the daemon, index, and MCP adapter fit together.

## Docs

- [architecture](architecture.md): internal structure and data flow
- [operating](operating.md): runtime behavior, failure modes, first moves
- [why](why.md): why this component exists
- [config](config.md): configuration reference

## License

BSD 3-Clause License - see the LICENSE file at the repository root.
