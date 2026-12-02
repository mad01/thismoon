# CLI reference

Every `csl` subcommand, grouped by purpose. Flags use long form unless a short flag exists. Required flags are marked in the table.

Every command that reads repos loads the config file — `--config`, else `$CSL_CONFIG`, else `config.yaml` in the XDG config directory — and walks the configured `dirs`. See [configuration](configuration.md) for the schema.

## Index summary

| Command | Purpose |
|---|---|
| [`csl search`](#csl-search) | Search code across all indexed repos |
| [`csl count`](#csl-count) | Count matches, optionally grouped by repo or language |
| [`csl hybrid`](#csl-hybrid) | Fuse lexical and semantic results with Reciprocal Rank Fusion |
| [`csl semantic docs`](#csl-semantic-docs) | Search the configured docs sources' markdown by meaning |
| [`csl read`](#csl-read) | Read a file from a named repo by relative path |
| [`csl ask`](#csl-ask) | Answer a question over the files a search selects, with a hosted worker model |
| [`csl outline`](#csl-outline) | Rank a repo's definitions by how many other files reference them |
| [`csl repo`](#csl-repo) | List or interactively pick a repo |
| [`csl index`](#csl-index) | Manage the zoekt index (status, repair, clean) |
| [`csl hooks`](#csl-hooks) | Install a `post-merge` git hook to auto-reindex on `git pull` |
| [`csl doctor`](#csl-doctor) | Report index and daemon health |
| [`csl config`](#csl-config) | Show which config file is read and the settings in effect |
| [`csl query`](#csl-query) | Validate a zoekt query without running it |
| [`csl mcp`](#csl-mcp) | Start the MCP stdio server (for Claude Code) |
| [`csl docs`](#csl-docs) | Print the operating doc, or the CLAUDE.md section with `--claude-md` (`--cli` for the CLI-only form) |
| [`csl shell-init`](#csl-shell-init) | Print the `repo` and `repo-sync` shell functions for `eval` |
| [`csl version`](#csl-version) | Print the build version |

---

## `csl search`

Search code across all indexed repos using zoekt query syntax.

### Synopsis

```sh
csl search [flags] <pattern>
csl search --serve                 # start daemon in foreground
csl search --stop                  # stop the running daemon
```

### Description

`csl search` tries the daemon first, falling back to an in-process search if the socket is unreachable. Before that, it indexes every repo in the search's scope that the index has never held, reports progress on stderr, and then runs the query in-process. With more than 8 such repos it first prints `Checking N repo(s) not indexed yet...`, since it runs git on each before the first build starts. On the first search after a clean install (or after `csl index --clean`) that is every configured repo. A search narrowed by `--repo` or `--docs` indexes only the repos it covers, and a later search with a wider scope indexes the rest.

A search does not wait for the sync lock. While another process holds it (`csl sync`, `csl index`, or the `csl web` refresh), the search runs no git for them, answers without the repos it could not index and says how many on stderr; a later search indexes them. The built repos are recorded in batches as the search goes: every 50 repos or every second, and at the end. A first search cut short keeps every batch it saved. A repo whose build fails is left out of that search with one line on stderr, and the next search or `csl index` tries it again. The `Indexing N repo(s)` line counts only the repos git can fingerprint, since a repo it cannot is skipped. A repo with no commits (a fresh `git init`) is not missing to a search: git cannot fingerprint it, so nothing could record it. The search runs no git and takes no lock for it, reading its git files instead. `csl index` writes its shards on every run, so searches find its files, but records nothing, and `csl index --status` lists it as `no-commits`. Its first commit makes it missing like a fresh clone, and the next search, `csl count`, `csl index` or `csl sync` builds and records it.

A repo git refuses to fingerprint is not built either: a clone another user owns, which git calls dubious ownership, or a reftable repo with staged files and no commit. The first search that meets it remembers the refusal in `state.json` and prints one line naming the repo, git's reason and `csl index`. Later searches and counts run no git and take no lock for it and say nothing, until its HEAD moves (a commit, a checkout or a pull), which makes it missing again; a reftable repo's first commit is picked up that way. A fix that moves no HEAD file, such as a changed owner, is not seen by a search: run `csl index` (or `csl sync`), which tries every such repo on every run and records it once git reads it. `csl index` names each repo git still refuses on stderr, three at most, and `csl index --status` lists them all as `git-refused` with git's reason.

A search does not refresh a repo the index already holds. A stale repo (new commits, dirty tree, branch switched) answers from its last build until something rebuilds it: `csl sync`, `csl index`, a drain of the reindex queue (`csl index --drain`, or the sync that drains it), or the `csl web` background refresh. When the daemon answers, nothing checks for stale repos. Only on the in-process fallback does a search start a rebuild of the stale repos after it answers. That rebuild runs in the same process, which usually exits before it ends. `--reindex` rebuilds the search's repos before it answers.

A query that is empty, only quotes, or has an unbalanced quote is refused with the fix, and the command exits non-zero without searching.

When a search comes back empty, `csl search` explains it the way the `csl_search` MCP tool does; both run the same code. If the query has two or more AND terms and some match no file at all while others do, it reruns once without those terms and prints the rerun's results. A line on stderr names the dropped terms first:

```text
relaxed: dropped 'zzz' (0 files); showing results for `retry backoff`
```

Otherwise stdout says `no matches` and stderr carries the zero-result hint. The hint shows how zoekt parsed the query and how many files each AND term matches on its own. It also gives the repos the filters covered, the index age, and notes on known traps. `--toon` prints the same stderr lines. `--json` carries them as fields instead (see the flags table).

There is no `--offset`. To see past the first page, raise `--limit` and slice the output in the shell, for example `csl search "TODO" --limit 200 | sed -n '51,100p'` for files 51 to 100.

`--docs` keeps the search to the docs sources listed under `semantic.docs.sources` in `config.yaml`: the listed repos, the listed paths inside them, and markdown files only. These are the files the [docs index](semantic.md#the-docs-index) holds, searched by word instead of by meaning, so `--docs` needs no embedding model and works while `semantic.docs.enabled` or `semantic.enabled` is off. Every other flag still works, and `--repo`, `--file` and `--lang` narrow the scope further, never past it.

A listed source that is not in the index (no checkout, or one a config filter drops) is named on a `docs:` line on stderr, and the other sources still answer. With no source listed the command fails with one line naming the config file. It searches the main index, so it cannot be combined with `--worktree`, and a `--repo` that selects the worktree you are in does not pick the worktree. One difference from the docs index remains. The docs index lists the files git tracks, while the lexical index walks the checkout. So an untracked markdown file inside a source shows up here and not there. Both leave out symlinks.

### Flags

| Flag | Default | Description |
|---|---|---|
| `-r, --repo <regex>` | `""` | Restrict to repo names matching this regex or substring, case-insensitive, the same match as the `csl_search` `repo` parameter |
| `-l, --lang <name>` | `""` | Restrict to a single language (e.g. `go`, `python`, `swift`) |
| `-f, --file <regex>` | `""` | Restrict to file paths matching this regex (e.g. `\.go$`) |
| `-o, --output-mode <mode>` | `files_with_matches` | `files_with_matches` prints unique paths; `content` prints matching lines with context, grouped per file (see below) |
| `-C, --context-lines <n>` | `0` | Context lines around each match. Only applies to `content` mode |
| `--limit <n>` | `50` | Maximum number of file results |
| `--case-sensitive` | `false` | Force case-sensitive matching. Default is smart case (case-insensitive unless the query has uppercase) |
| `--reindex` | `false` | Synchronously re-index before searching |
| `--docs` | `false` | Keep the search to the markdown of the docs sources in `semantic.docs.sources` (see above); needs no model |
| `--json` | `false` | Emit a JSON object: `matches` holds the match objects. After an empty first search it also carries `relaxed_query` and `dropped_terms` (the rerun's results are in `matches`) or `zero_result_hint` |
| `--toon` | `false` | Emit results as [TOON](https://github.com/alpkeskin/gotoon), a compact format designed for LLM consumption |
| `--serve` | `false` | Run the search daemon in the foreground (blocks until `SIGINT` or idle timeout) |
| `--stop` | `false` | Send a shutdown request to the running daemon |

### Query syntax

`csl` passes the pattern to zoekt's query parser. The common operators:

| Syntax | Meaning |
|---|---|
| `foo` | Literal substring match |
| `foo.*bar` | Regular expression |
| `"func Walk"` | Quoted phrase — exact match with spaces |
| `foo bar` | Space-separated terms are AND |
| `foo\|bar` | OR |
| `-test` | NOT |
| `repo:<regex>` | Restrict to repos matching |
| `file:\.go$` | Restrict to file paths matching |
| `lang:go` | Restrict to a language |
| `sym:Name` | Restrict to symbol definitions (functions, types, methods, classes); content hits carry `kind` |
| `case:yes` | Case-sensitive this term |

`content` mode prints ripgrep `--heading` style, the same grammar as the `csl_search` MCP tool's text format. Each file gets one `repo/path` header. A matching line prints as `LINE:COL:text` (`COL` is the 1-based column where the match starts, as with ripgrep `--column`; the MCP text form prints `LINE:text` without it). A context line prints as `LINE-text`, and a blank line sits between files. Hits that sit within each other's context window merge into one block, so every line prints once; `--` separates blocks that are not adjacent in the file. A `sym:` hit's line ends with `kind=<kind>` (plus `parent=<name>` when nested). `--json` keeps one entry per matching line in `matches`, each with its own `before`/`after` context.

Regex metacharacters inside the pattern need shell-escaping too. Validate a tricky query first with [`csl query`](#csl-query).

### Examples

**Find a function across every repo:**

```sh
csl search "func Walk"
```

**Narrow to one repo and one language, show surrounding context:**

```sh
csl search "fmt\.Errorf" --repo thismoon --lang go --output-mode content -C 3
```

**Machine-readable output for piping into tools:**

```sh
csl search "import.*cobra" --file "\.go$" --limit 10 --json | jq -r '.matches[].file'
```

**Force a re-index before searching, useful after a manual git checkout:**

```sh
csl search --reindex "NewBuilder"
```

**Search the docs sources by word, with no embedding model:**

```sh
csl search "retention" --docs -o content
```

---

## `csl count`

Count matches across indexed repos, optionally grouped.

### Synopsis

```sh
csl count [flags] <pattern>
```

### Description

Takes the same query syntax as `csl search`. Goes through the daemon first, falling back to in-process. Exits with a single total unless `--group-by` is set.

Before it counts, it indexes the repos in its scope that the index has never held, the way [`csl search`](#csl-search) does. It prints the same stderr lines: progress, one line per failed build, one line for a repo git refuses the first time a call meets it, and one line saying how many repos it counts without while another process holds the sync lock. When it built any, it counts in-process, since the daemon loads new shards only once it sees them. The check walks the configured `dirs` once per count, reads `state.json`, and runs git only for the repos it finds missing, once it holds the sync lock.

`--docs` keeps the count to the docs sources listed under `semantic.docs.sources`, the same files [`csl search --docs`](#csl-search) searches, by the same rule. It needs no embedding model and works while `semantic.docs.enabled` is off. `--repo` and `--lang` narrow the scope further, never past it. A listed source that is not in the index is named on a `docs:` line on stderr, and the other sources still count. With no source listed the command fails with the line `csl search --docs` gives. It counts the main index, so it cannot be combined with `--worktree`, and a `--repo` that selects the worktree you are in does not pick the worktree.

### Flags

| Flag | Default | Description |
|---|---|---|
| `-r, --repo <regex>` | `""` | Restrict to repo names matching this regex or substring, case-insensitive, the same match as `csl search --repo` and the `csl_count` `repo` parameter |
| `-l, --lang <name>` | `""` | Restrict to a language |
| `--group-by <key>` | `""` | Group counts by `repo` or `language` |
| `--names` | `false` | With `--group-by`: print only the group names, one per line, no counts and no total |
| `--docs` | `false` | Keep the count to the markdown of the docs sources in `semantic.docs.sources` (see above); needs no model |
| `--json` | `false` | Emit results as JSON |

### Examples

**Single total:**

```sh
csl count "TODO"
```

**Per-repo breakdown:**

```sh
csl count "func.*Error" --group-by repo
```

Output:

```
mad01/thismoon                           87
myorg/service-a                          55

total: 142
```

**Per-language breakdown, filtered to Go files:**

```sh
csl count "import" --lang go --group-by language
```

**Every repo that matches, as a list for the next command:**

```sh
csl count "uses: .*/deploy" --group-by repo --names
```

Output:

```
mad01/thismoon
myorg/service-a
```

A count has no result cap, unlike `csl search --limit`, so this is the way to build a complete repo list from a pattern. Pipe it on: `csl count "<pattern>" --group-by repo --names | xargs -n1 ...`.

**Count in the docs sources only, per repo:**

```sh
csl count "retention" --docs --group-by repo
```

---

## `csl hybrid`

Search code by fusing lexical (zoekt) and semantic (vector) results using Reciprocal Rank Fusion (RRF).

### Synopsis

```sh
csl hybrid [flags] <query>
```

### Description

`csl hybrid` runs both a zoekt lexical search and a semantic vector search, then merges the results with Reciprocal Rank Fusion (RRF). A file's fused score is the sum of `1/(k+rank)` over the result lists it appears in, so a file present in both lists outranks a file topping only one. Fusion is file-level, with lexical results collapsed to one rank per `(repo, path)`. Default k=60 (Cormack et al. 2009).

Daemon-first with in-process fallback, same as `csl search`. When the semantic index is not built, degrades to lexical-only and prints a note to stderr.

### Flags

| Flag | Default | Description |
|---|---|---|
| `-r, --repo <regex>` | `""` | Restrict to repos matching this regex or substring |
| `-l, --lang <name>` | `""` | Restrict to a single language (e.g. `go`, `python`) |
| `--limit <n>` | `50` | Maximum number of results |
| `--rrf-k <n>` | `60` | RRF constant k |
| `--expand <n>` | `0` | Extra source lines above and below each matched chunk |
| `--json` | `false` | Emit results as JSON |

### Examples

**Natural-language query with exact-match coverage:**

```sh
csl hybrid "retry failed HTTP requests"
```

**Narrow to one repo and language:**

```sh
csl hybrid "parse config file" --repo thismoon --lang go
```

**JSON output:**

```sh
csl hybrid "error handling middleware" --limit 10 --json
```

---

## `csl semantic docs`

Search the docs index: the markdown of the repos and folders `semantic.docs.sources` lists, by meaning.

### Synopsis

```sh
csl semantic docs <question> [--limit N] [--repo <re>] [--path <folder-or-file>] [--json]
```

### Description

The docs index holds only the markdown of the configured sources, cut into sections and embedded with the docs model (`qwen3-embedding:0.6b` by default). It never holds code: for exact words or code use `csl search`, and `csl search --docs` for exact words in the same sources. Results are files, best first, each with up to three of its best sections: the heading trail, the line range, the score and the start of the section's text.

The docs index is off by default: set `semantic.docs.enabled: true` beside `semantic.docs.sources` in `config.yaml`, then build it with `csl index --docs`. While it is off the command prints one line saying the index is disabled and which key turns it on, and exits 1; enabled with no built store, it says to run `csl index --docs` and exits 0. A store built with another model or pin is left out of the search, with a note, until the next build. With `semantic.docs.model_sha256` set and a store built under that pin, a model file that does not match the pin makes the command exit 1 with a `docs model pin:` error before the question is embedded. The search runs in process, not through the daemon. See [semantic search](semantic.md#the-docs-index).

Before it answers, the search brings the stores it reads up to date: it hashes the tracked markdown of each source, embeds up to 5 files changed since the build, 48 KB together, and drops removed ones. That adds about 0.4 s per median note and about 3 s at most, and with a model pin set about 0.25 s more to hash the model file. It embeds with no lock held and takes the sync lock `csl index --docs` holds only to merge and save. With more changed, one file over 48 KB, or the model not ready, it embeds none of them and answers from the stores as built, still dropping removed files; with the lock held by another writer, it answers from what it embedded without saving it. Either way it prints one note first, such as `note: 3 file(s) changed since the build: run csl index --docs`. See [how a search stays fresh](semantic.md#how-a-search-stays-fresh).

### Flags

| Flag | Default | Description |
|---|---|---|
| `--limit` | `10` | Maximum number of files |
| `--repo` | `""` | Case-insensitive regex matched against the source's `org/repo` name |
| `--path` | `""` | Repo-relative folder or file, such as `docs/adr/`: a folder matches the files under it (not `docs/adr-old/`), a file matches itself |
| `--json` | `false` | Print the `csl_docs_search` JSON object |

### Examples

```sh
csl semantic docs "what is our rule for retries"
```

Output:

```
acme/standards/reliability.md score=0.71
  42-60 0.71 Reliability > Retries
    Retry with backoff, at most three times, and only idempotent calls.
  61-75 0.64 Reliability > Retry budgets
    A retry budget caps the extra load retries put on a service.

acme/platform/docs/adr/0007-retry-policy.md score=0.58
  1-24 0.58 Retry policy
    We retry idempotent calls only, with jittered backoff.

2 files
```

**Only decision records:**

```sh
csl semantic docs "why did we pick postgres" --path docs/adr/
```

---

## `csl read`

Read a file from a named local repo.

### Synopsis

```sh
csl read --repo <name> [flags] <path>
```

### Description

Resolves `--repo` against every configured repo using substring match (not regex). The file path is relative to the repo root. Lines are 1-based; `--start-line 0` or `--end-line 0` means open-ended.

`<path>` must stay inside the repo: an absolute path, a `..` escape, or a symlink that resolves outside the checkout is refused.

### Flags

| Flag | Required | Default | Description |
|---|---|---|---|
| `-r, --repo <name>` | yes | — | Repo name to read from. Substring match |
| `--start-line <n>` | no | `0` | First line to show (1-based, 0 for start) |
| `--end-line <n>` | no | `0` | Last line to show (1-based inclusive, 0 for end) |
| `--json` | no | `false` | Emit as JSON: `{repo, path, lines: [{number, text}]}` |

### Examples

```sh
csl read internal/cli/root.go --repo thismoon
csl read main.go --repo thismoon --start-line 10 --end-line 30
csl read README.md --repo thismoon --json
```

---

## `csl ask`

Answer a question over the files a search selects. A hosted worker model reads the files whole and answers, so the files never reach the caller. It is the CLI form of the [`csl_ask`](mcp.md#csl_ask) MCP tool and builds the same corpus.

### Synopsis

```sh
csl ask <question> -q <query> [-q <query> ...] [flags]
csl search <query> --limit 5000 | csl ask <question> --files-from - [flags]
```

### Description

Pick it over a whole-file read when a file runs to 300 lines or more, or the question spans several files, and only the answer is needed. A named file is a query: `-q 'f:^path/to/file\.go$'`, with `--repo '^org/repo$'` to pin the repo. For lines you will edit, read them with [`csl read`](#csl-read): an edit needs the real content.

With `-q`, the queries run in files mode the way `csl_search_multi` runs them. The corpus is the union of their files in rank order, taking turns across queries. With `--files-from`, the corpus is the `org/repo/path` lines read from stdin (`-`) or a named file, in the order given; that is the format `csl search` prints without `-o content`, and a `no matches` line is ignored. Each query selects up to 500 files, and each file is read whole. The corpus stops at `--max-files` and `--max-lines`. A file that can't go in is skipped and the next takes its place, and `--json` lists every skipped file with its reason. A query whose AND terms partly match no file is rerun without them, as `csl search` reruns it, and keeps its files.

The answer prints on stdout and one footer line on stderr: `corpus: N files, L lines[, S skipped][, truncated]; <backend>/<model>; $0.000`, where the dollar figure is the list price of the call. `truncated` means matching files were never read: a cap was reached first, or a query matched more than 500 files. A relaxed query adds `; relaxed: <query> -> <relaxed_query>` to the footer, and `--json` lists it under `relaxed` with its dropped terms. The worker comes from the `ask` keys of the config file. With no `ask.backend` it is a LiteLLM proxy when `LITELLM_BASE_URL` is set, else the `claude` CLI on `PATH`, else OpenRouter when `OPENROUTER_API_KEY` is set; `csl doctor` names the one that resolves (`ask-backend`). Nothing reaches the worker when no query matches a file, and the error then carries each query's zero-result hint, as `csl search` prints it. A Ctrl-C cancels a running worker call.

### Flags

| Flag | Required | Default | Description |
|---|---|---|---|
| `-q, --query <query>` | one of `-q` or `--files-from` | | Zoekt query selecting files; repeat for up to 10 |
| `-r, --repo <regex>` | no | `""` | Restrict every query to repo names matching this case-insensitive regex |
| `-l, --lang <lang>` | no | `""` | Restrict every query to files of this language |
| `-f, --file <regex>` | no | `""` | Restrict every query to file paths matching this regex |
| `--max-files <n>` | no | `20` | Most files the worker reads, at most 100 |
| `--max-lines <n>` | no | `6000` | Most lines across those files, at most 20000 |
| `--per-repo` | no | `false` | Ask once per repo; the answers print under an `## org/repo` heading each |
| `--files-from <file>` | one of `-q` or `--files-from` | | Read `org/repo/path` lines from this file, or from stdin for `-`. Takes no `-q`, `--repo`, `--lang` or `--file` |
| `--json` | no | `false` | Print the `csl_ask` JSON object: `{answer, backend, model, corpus, usage, per_repo?}` |

### Examples

```sh
csl ask "which flags does csl search accept" -q 'sym:searchCmd' --repo thismoon
csl ask "how does each service resolve its port" -q 'ResolvedPort' -q 'DefaultPort' --per-repo
csl search 'backoff' --file '\.go$' --limit 5000 | csl ask "how is the backoff computed" --files-from -
csl ask "what does this file do" -q 'f:^services/csl/internal/cli/search\.go$' --repo '^mad01/thismoon$' --json
```

---

## `csl outline`

Rank a repo's definitions by how many other files reference them.

### Synopsis

```sh
csl outline [flags] <repo> [path]
```

### Description

Prints every definition the tree-sitter extractor finds in `<repo>`, or under `[path]` inside it, grouped by file. Definitions are ranked by the number of other files in the repo that mention the name as a whole identifier. Files appear in the order of their best symbol; each symbol is one line, `LINE kind name (parent)  refs=N`. `<repo>` is a case-insensitive regex that must match exactly one discovered repo. `[path]` narrows which files define; references are always counted across the whole repo. Test files stay out of both sides unless `--include-tests` is set, and fields, enumerators, and markdown headings stay out unless `--kinds` names them. The command reads the working tree directly, so it needs no index. When `--limit` cuts the list, the last line says how many symbols exist and the next `--limit` that returns them all, or 500 (the hard cap) when there are more. Past 500, narrow with `[path]` or `--kinds`. The MCP tool `csl_outline` returns the same object and text; the reference-count rule is in [mcp.md](mcp.md#csl_outline).

### Flags

| Flag | Required | Default | Description |
|---|---|---|---|
| `--kinds <list>` | no | all but `field`, `enumerator`, `section` | Keep only these kinds, comma-separated: `interface`, `struct`, `class`, `type`, `typealias`, `enum`, `namespace`, `function`, `method`, `methodSpec`, `const`, `var`, `field`, `enumerator`, `section` |
| `--limit <n>` | no | `100` | Maximum symbols to print (hard cap 500). When it cuts the list, the last line names the total and the next `--limit` to pass |
| `--include-tests` | no | `false` | Include test files in definitions and reference counts |
| `--max-files <n>` | no | `20000` | Stop the walk after this many files and mark the result truncated |
| `--json` | no | `false` | Emit as JSON: `{repo, path, files_scanned, symbols_total, symbols_skipped, truncated, next_limit, files_capped, symbols: [{name, kind, parent, file, line, refs}]}` |

### Examples

```sh
csl outline thismoon
csl outline thismoon services/csl/internal
csl outline thismoon --kinds struct,interface --limit 20
csl outline thismoon docs --kinds section
csl outline thismoon services/csl --json
```

---

## `csl repo`

Discover and pick git repos.

### Synopsis

```sh
csl repo                    # interactive picker
csl repo <query>            # print the single matching repo's path
csl repo --list             # tab-separated name + path
csl repo --list --skipped   # the repos discovery dropped, with the reason
csl repo --json             # structured output
csl repo --toon             # TOON-encoded output for LLMs
csl repo --component <s>    # only repos whose catalog descriptor names this component
csl repo --owner <s>        # only repos whose catalog descriptor has this owner
csl repo --system <s>       # only repos whose catalog descriptor is in this system
```

### Description

Without flags, `csl repo` opens an interactive picker and prints the absolute path of the selected repo on stdout, useful for `cd $(csl repo)` workflows.

With a query argument, it skips the picker and prints the path of the single repo whose `org/repo` name contains the query (case-insensitive). Zero or multiple matches exit non-zero; the multi-match error lists the candidates. Combined with `--list`/`--json`/`--toon`, a query filters the output instead of erroring.

`--component`, `--owner`, and `--system` narrow the set to repos whose root catalog descriptor (`catalog-info.yaml` or `service-info.yaml`, a Backstage-shaped Component; see [configuration](configuration.md#catalog-descriptor)) has a matching `metadata.name`, `spec.owner`, or `spec.system` (case-insensitive substring). A repo with no descriptor never matches, whatever the pattern. They compose with the positional query and with `--list`/`--json`/`--toon` (all set filters must match). On their own, without a positional query, they open the picker over the narrowed set; when exactly one repo is left they print its path directly instead. A query that matches nothing (positional or catalog filters) errors with `no repos match query "<set fields>"`, naming the fields that were set.

`--skipped` answers the opposite question: which repos the walk found under `dirs` and then dropped, and why. Each line is `name<TAB>path<TAB>reason`, where the reason is one of `host <h> not in index.hosts`, `no remote (index.hosts is set)`, or `excluded by hooks.post_merge.exclude`. It implies `--list`, composes with `--json`/`--toon` (each entry then also carries `remote` and `host`, which is where an SSH alias shows up as the host), and a query filters it the same way. When a filter drops every repo, the plain commands fail with a message that names the filter and the counts and points here.

The picker is csl's own (`internal/picker`), not [go-fuzzyfinder](https://github.com/ktr0731/go-fuzzyfinder). It uses go-fuzzyfinder's matching package, so the fuzzy match behaves the same. Drawing goes through `tcell` directly because the picker needs to color parts of a line, which go-fuzzyfinder can't do.

Each line reads `org/repo  <component>  owner:<owner>  system:<system> @ <path>`. The component name appears only when it differs from the repo's short name. Matched characters highlight green. The repo name keeps the default color and the component is cyan. The owner is magenta and the system is blue. The owner and system labels are dim, and so is the path. `NO_COLOR` (any non-empty value) turns all color off.

The query works like fzf's extended search. Space-separated words are matched on their own and every one has to hit, in any order, so `system:foo bar` finds the lines that hold both.

The selected row sits on a band derived from the terminal's own background. Before taking the screen, the picker asks for that color over OSC 11. It steps the color a little toward white on a dark theme or toward black on a light one, so the band reads as the theme's selection tone. A terminal that doesn't answer within 100ms gets the palette's bright black instead. Dim text on that row is lifted to the default foreground so the path stays readable.

Enter selects and Esc or Ctrl-C aborts. Up/Down or Ctrl-P/Ctrl-N (also Ctrl-K/Ctrl-J) move the cursor. The query line edits like a shell prompt:

- Left/Right or Ctrl-B/Ctrl-F move by character.
- Alt-B/Alt-F and Alt-Left/Alt-Right move by word.
- Home/End or Ctrl-A/Ctrl-E jump to either end.
- Backspace and Delete (or Ctrl-D) remove the character on either side of the cursor.
- Ctrl-W removes the word before the cursor.
- Ctrl-U removes everything before the cursor.

### Flags

| Flag | Default | Description |
|---|---|---|
| `--list` | `false` | Print every repo, tab-separated: `name<TAB>path` |
| `--skipped` | `false` | Print the repos discovery dropped instead, tab-separated: `name<TAB>path<TAB>reason` (implies `--list`) |
| `--json` | `false` | Emit array of `{name, path, remote, host, component?, owner?, system?}` (implies `--list`; with `--skipped`, each entry adds `reason`) |
| `--toon` | `false` | TOON-encoded output under a `repos` key (implies `--list`; `skipped` key with `--skipped`) |
| `--component <s>` | `""` | Only repos whose catalog descriptor names this component (`metadata.name`), case-insensitive substring |
| `--owner <s>` | `""` | Only repos whose catalog descriptor has this owner (`spec.owner`), case-insensitive substring |
| `--system <s>` | `""` | Only repos whose catalog descriptor is in this system (`spec.system`), case-insensitive substring |

### Examples

```sh
cd $(csl repo)                      # pick and cd
cd $(csl repo thismoon)             # jump straight to the match
csl repo --list | grep service-
csl repo --json | jq '.[] | .host' | sort -u
csl repo --list --skipped           # why is my repo missing?
csl repo --json --skipped | jq '.[] | select(.reason | startswith("host"))'
csl repo --system thismoon          # open the picker over one system's repos
csl repo --list --owner platform    # everything the platform team owns
csl repo --json --system thismoon | jq '.[] | .name'
```

A shell function makes the jump a habit — bare `repo` opens the picker, `repo <query>` cd's straight there. [`csl shell-init`](#csl-shell-init) prints it, so the body has one owner:

```sh
# ~/.zshrc
eval "$(csl shell-init zsh)"
```

---

## `csl index`

Manage the zoekt index.

### Synopsis

```sh
csl index                   # re-index stale repos only
csl index --all             # force re-index of every repo
csl index --repo <path>     # re-index a single repo by absolute path
csl index --status          # report per-repo freshness
csl index --repair          # validate and drop corrupted shards
csl index --clean           # delete the index, keeping the lock file
csl index --docs            # build or refresh the docs index
csl index --docs --status   # each docs source's store
```

### Description

By default, `csl index` diffs the current repo fingerprints against `state.json` and re-indexes only the repos whose fingerprint changed. The fingerprint covers HEAD, branch, `git status --porcelain`, and the index format version, so any commit, checkout, or working-tree change triggers a re-index. So does an upgrade that changes what a shard holds (every repo re-indexes once).

Every `csl index` write, including `--repo`, `--drain`, `--docs`, `--repair` and `--clean`, takes the sync lock shared with `csl sync` and the `csl web` background refresh. While another writer holds it, the command waits up to 2 seconds, which covers a docs search's merge or a one-repo reindex, then fails and names the holder's PID instead of writing beside it. Wait for that writer to finish, or check `csl doctor` if no sync should be running.

Each git call that reads a repo's state is killed after 5 minutes. A repo whose git runs that long is left as it was for the run, even with `--all`: no build, no record, and its old shards kept. One `warning:` line on stderr names it and the bound. The next run tries it again. `--repo` and `--drain` read each repo's state before they build it, so they skip such a repo the same way; `--repo` then exits 1.

`--repair` opens every `*.zoekt` shard, parses its metadata, and removes any that fail to read. Run `csl index` after repair to rebuild affected repos.

`--docs` brings the docs index in step with `semantic.docs.sources`. It re-embeds the markdown whose content changed. It removes the store of a source no longer listed, and the files outside a narrowed path. A source with no checkout is reported, not a failure. It reaches Ollama only when a file needs embedding, or, with a model pin set, once at the start to check the model file. A file whose vector comes back all zeros or with a NaN is refused, named in the output, and makes the command exit non-zero after the rest is saved. A file reached through a symlink is skipped and named, and a configured path that holds no markdown file gets a warning line (paths match the letter case exactly); neither fails the command. The docs index is off until `semantic.docs.enabled` is true (default `false`). While it is off, `--docs` prints one line saying it is disabled and how to turn it on, exits 0, and touches nothing: no Ollama call, and any docs store on disk stays. With `--status` it prints the model file check and each source's store (built, files, chunks, changed, pin, model) and a warning for each configured path its store holds no file under, instead, or, while disabled, that line and the configured sources; plain `--status` adds one docs line under the repo table when sources are configured, with the changed count when it is not zero. `CHANGED` (`changed` in `--json`) counts the files a build would embed or drop in a built store's checkout, by the check a docs search runs before it answers. The model file check is three lines: `model file pinned:` (the pin, or `none`), `model file seen:` (the file's hash, marked `hashed` or `name only, not hashed`) and `model file check:` (`match`, `MISMATCH: <why>`, `unchecked: <why>` or `off`); `--json` carries the same as `model_check`, and each source's `model_sha256`. The status check uses the hash cache and gives up after 2 seconds, so a file not hashed yet shows `unchecked` with a note to run `csl doctor` or `csl index --docs`, which hash the file afresh.

With `semantic.docs.model_sha256` set, `--docs` hashes the model file at the start of every run, whether or not a file needs embedding, and checks it again before every embed request. A mismatch, or a check that cannot decide, ends the run with exit 1 and `embedding backend not ready: docs model pin: ...`; a failure at the start comes before any store is pruned or written, and one mid-run leaves that source's store as it was. See [semantic search](semantic.md#pinning-the-model-file).

### Flags

| Flag | Default | Description |
|---|---|---|
| `--all` | `false` | Re-index every repo, regardless of fingerprint |
| `--repo <path>` | `""` | Re-index a single repo by absolute path. Skips the global staleness check; updates that repo's `state.json` entry. Used by the `post-merge` git hook |
| `--status` | `false` | Print a status table instead of indexing |
| `--clean` | `false` | Delete everything in `search-index/` but the sync lock's file, under the lock |
| `--repair` | `false` | Validate shards, remove corrupted ones |
| `--docs` | `false` | Build the docs index from `semantic.docs.sources` (needs `semantic.docs.enabled: true`); with `--status`, report it |
| `--json` | `false` | JSON output for `--status` (and `--docs --status`) and `--repair` |

### Examples

**Status table:**

```sh
csl index --status
```

Output:

```
REPO                                     STATUS      DIRTY    INDEXED AT           BRANCH
mad01/thismoon                           fresh       no       2m12s ago            main
myorg/service-a                          stale       yes      1h4m ago             feat/auth
myorg/scratch                            no-commits  -        -                    -
myorg/vendored                           git-refused -        -                    -
  git: fatal: detected dubious ownership in repository at '/home/me/src/myorg/vendored'
```

`STATUS` is `fresh`, `stale`, `missing` (no entry in `state.json` yet; `csl index` or the next search builds it), `no-commits` (a repo with no commits, which git cannot fingerprint, so nothing records it until its first commit), `git-refused` (a repo with a commit that git refuses to fingerprint, with git's first line of output below it), or `timed-out` (git did not answer within its 5 minute bound during this check, so csl cannot tell; the bound is on the line below). The status check runs git on every repo, so a `git-refused` repo shows as `missing` once git reads it again; `csl index` then records it. `--json` gives the same values in `status`, and git's line in `reason`.

**Full rebuild:**

```sh
csl index --all
```

**Repair after a crash or bad disk:**

```sh
csl index --repair
csl index
```

**Reindex a single repo (what the post-merge hook calls):**

```sh
csl index --repo ~/code/src/github.com/myorg/foo
```

---

## `csl hooks`

Install a `post-merge` git hook into every discovered repo so the index refreshes automatically after `git pull`.

### Synopsis

```sh
csl hooks install               # write/update the hook in every non-excluded repo
csl hooks install --dry-run     # preview without writing
csl hooks uninstall             # remove csl-managed hooks
csl hooks status                # report per-repo hook state
```

### Description

Off by default. Enable via `hooks.post_merge.enabled: true` in the config file, then run `csl hooks install`. The installer writes the same hook script into every repo discovered through `dirs`, applying `hooks.post_merge.exclude`. Re-running is idempotent — identical files are skipped — so it is safe to wire into `ralph apply`.

The hook calls `csl index --repo <path>` in the background after each pull, keeping the search index in sync without blocking the pull.

See [hooks reference](hooks.md) for the config schema, exclusion semantics, the hook script itself, and the full subcommand reference.

---

## `csl doctor`

Run csl's self-checks, one line per check.

### Synopsis

```sh
csl doctor [--repair]
```

### Description

`doctor` prints one `ok` or `FAIL` line per check and exits nonzero when any check failed. Run it when searches look wrong or slow. The checks, in order:

| Check | What it verifies |
|-------|------------------|
| `config-loads` | the config file parses and, when it exists, sets at least one `dirs` entry. No config file is not a failure: the check passes and the report leads with the path to create |
| `repos-discovered` | a loaded config discovers at least one repo. Plain `ok` when every walked repo made it in; `ok` with the dropped counts (`N dropped by index.hosts (K with no remote), J excluded`) when a filter removed some. FAIL naming the filter when the walk found repos and dropped them all, or found none |
| `state-file-loads` | `state.json` parses; with `--repair`, a corrupt file is backed up and reset |
| `index-freshness` | every discovered repo's index matches its working tree; fails with the stale count. A machine with repos but none of them indexed yet passes with a note (the first search builds it). When discovery yielded nothing, this check steps aside with "no repos to check" rather than failing twice |
| `index-shards-valid` | every `.zoekt` shard opens cleanly |
| `search-server-responsive` | a running search server answers on its socket (a stopped server passes — it auto-starts) |
| `catalog-descriptors` | every catalog descriptor discovery found reads cleanly. Passes with a note when no repo carries one (`--owner`/`--system` lookups then match nothing); FAILs naming each repo and descriptor it couldn't read or follow; skipped when `repos-discovered` already failed |
| `ask-backend` | the worker model `csl ask` and `csl_ask` would use. Passes with a note naming the backend, model and effort, or naming what to set when none resolves (search works without one). FAILs only on an `ask.backend` or `ask.effort` value that does not exist |
| `docs-model-pin` | the file Ollama loads for the docs model against `semantic.docs.model_sha256`, hashed afresh. Passes with `file sha256 <hash> matches the pin`; with no pin, passes naming the digest in the file name Ollama reports, not hashed; with the docs index disabled, passes with a note and calls no model. FAILs on a mismatch (another file, or a manifest that lists a second weight file), or when the check cannot decide (a remote Ollama, a cloud model, a file it cannot read, a modelfile with a second `FROM`, `ADAPTER` or `DRAFT` line, a manifest it cannot read), naming the cause. See [semantic search](semantic.md#pinning-the-model-file) |
| `web-ui-reachable` | the `csl web` process answers on its effective base URL — `web.base_url`, else `http://127.0.0.1:$CSL_PORT` (web-only; search works without it) |
| `web-ui-version-skew` | the running web process was built from the same commit as this binary (web-only) |

The same checks are available to an agent with no shell as the `csl_doctor` MCP tool, which returns the report as JSON and never repairs.

A stale-index FAIL self-heals: searches answer from the old shards until the next sync or `csl search` reindexes them, or `csl index` does it synchronously. On a clean pass the last line points at `csl docs`, the embedded operating doc.

### Example output

```
ok config-loads
ok repos-discovered (17 repos, 2 dropped by index.hosts (1 with no remote))
ok state-file-loads
FAIL index-freshness: 3 of 17 repos stale, dirty, or unindexed; the next sync or 'csl search' reindexes them, 'csl index' does it now
ok index-shards-valid
ok search-server-responsive
ok catalog-descriptors
ok ask-backend (csl_ask answers with claude/claude-haiku-5-5, effort low)
ok web-ui-reachable
ok web-ui-version-skew
```

---

## `csl config`

Show which config file csl reads and the settings in effect.

### Synopsis

```sh
csl config
```

### Description

The first line names the resolved path and how it went — `loaded`, `missing, defaults in use`, or `parse error: <err>`. Below it is the config csl is actually running on: the file's values with every default filled in, printed as YAML in the same shape the file takes. A broken file is not fatal; the header says so and the defaults print anyway.

`csl config --help` carries an annotated example documenting every key, so a fresh machine can be configured without this page. Pair it with `doctor`: doctor shows the state csl resolved, config shows which file and key to change.

### Example output

```
config file: /Users/you/.config/csl/config.yaml (loaded)

dirs:
    - /Users/you/code/src
hooks:
    post_merge:
        enabled: false
        exclude: []
sync:
    concurrency: 8
index:
    hosts:
        - github.com
    allow_hidden_dirs: []
semantic:
    enabled: false
    sync: false
    ollama_url: http://localhost:11434
    embed_model: unclemusclez/jina-embeddings-v2-base-code:f16
    dim: 768
daemon:
    idle_timeout_minutes: 10
web:
    base_url: http://127.0.0.1:7424
```

The printed `web.base_url` is the effective one: with the key unset it is derived from `CSL_PORT`, so this line also tells you where the other surfaces think the UI is.

---

## `csl query`

Validate and parse a zoekt query without running it.

### Synopsis

```sh
csl query [--json] <pattern>
```

### Description

Useful when the query has escaped regex metacharacters and you want to confirm the parser sees what you mean. Returns the parsed tree on success, or the parse error plus a fixing hint on failure.

### Examples

```sh
csl query "func Walk"
# valid: true
# parsed: (and substr:"func Walk")

csl query "func \(Walk"
# valid: false
# error: ...
# hint: Escape special regex characters with backslash, e.g. "func \(Walk"
```

---

## `csl mcp`

Start the MCP stdio server.

### Synopsis

```sh
csl mcp
```

### Description

Reads JSON-RPC 2.0 requests from stdin, writes responses to stdout, and exits when stdin closes. The MCP client spawns one per session; there is no persistent server.

Register with Claude Code:

```sh
claude mcp add --scope user csl -- csl mcp
```

Smoke test without an MCP client:

```sh
( printf '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"smoke","version":"0"}}}\n{"jsonrpc":"2.0","method":"notifications/initialized"}\n{"jsonrpc":"2.0","id":2,"method":"tools/list"}\n'; sleep 1 ) | csl mcp
```

Expected: an `initialize` response followed by `tools/list` listing ten `csl_*` tools with their input/output schemas. See [MCP reference](mcp.md) for per-tool details.

---

## `csl web`

Serve the code search web UI on localhost.

### Synopsis

```sh
csl web [--port <port>]
```

### Description

Starts an HTTP server bound to `127.0.0.1` only (never `0.0.0.0`), serving a
browser UI over the same zoekt index as `csl search`. The main page has a query
box and example queries; the Examples tab lists more. Results are grouped by repo
and file, link to the file on its git host (`/blob/HEAD/<file>#L<line>`), and can
be expanded inline. Searches use the daemon when available and fall back to an
in-process search otherwise.

The frontend is embedded in the binary. A JSON API backs the UI and is safe to
call directly:

- `GET /api/search?q=<query>&mode=files|content&repo=&lang=&file=&limit=&context=`
- `GET /api/read?repo=<name>&file=<path>&start=&end=`
- `GET /api/repos`
- `GET /healthz`

### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--port` | `7424` | Port to listen on (loopback only). |

### Examples

```sh
csl web                       # serve on http://localhost:7424
csl web --port 8080           # serve on a different port

# Run as a background service via a process manager:
t-man add --name csl-web -- csl web --port 7424
```

See [Web UI](web.md) for the full UI and API reference.

---

## `csl docs`

Print the operating doc embedded in the binary, or the CLAUDE.md section.

### Synopsis

```sh
csl docs
csl docs --claude-md
csl docs --claude-md >> ~/.claude/CLAUDE.md
csl docs --claude-md --cli
```

### Description

Without flags, prints `operating.md` rendered with the paths this install resolves (state directory, daemon log, web base URL): how csl runs, where state lives, failure modes, and first moves. With `--claude-md`, prints the csl rules fragment (`claude-md.md`, the file the csl recipe links to `~/.claude/CLAUDE.csl.md`). It tells Claude Code to use csl before any filesystem walk, and to pick the MCP tools for answers that fit one call and the CLI for fleet-wide searches. It also covers the repo health flow, the CLI commands, and the zoekt query rules. Tests check that it names every tool `csl mcp` registers, that every command and flag in its CLI block exists, and that the README excerpt under "Add this to your CLAUDE.md" is a verbatim part of it.

With `--claude-md --cli`, prints the CLI-only fragment (`claude-md-cli.md`) for a machine where csl is on PATH but `csl mcp` is not registered: the same rules, repo discovery flow, query syntax and worked fleet questions, with every call as a shell command and no MCP tool named. Its CLI and query-syntax sections are byte for byte those of the full fragment, and a test keeps them that way. `--cli` without `--claude-md` is an error.

### Flags

| Flag | Default | Description |
|---|---|---|
| `--claude-md` | `false` | Print the csl rules fragment instead of the operating doc |
| `--cli` | `false` | With `--claude-md`: print the CLI-only fragment, for a machine without the csl MCP server |

---

## `csl shell-init`

Print the `repo` and `repo-sync` shell functions.

### Synopsis

```sh
csl shell-init zsh
csl shell-init bash
eval "$(csl shell-init zsh)"     # in ~/.zshrc
```

### Description

Prints two functions to stdout, one per line, ending with a newline:

```sh
repo() { local d=$(csl repo "$@"); [[ -n "$d" ]] && cd "$d"; }
repo-sync() { csl sync; }
```

`repo <query>` jumps to the single repo matching the query and bare `repo` opens the fuzzy picker; `repo-sync` runs `csl sync`. The bodies are the same ones the ralph recipe in this repo defines through `[shell.functions]`, and a test asserts they match, so a machine set up either way gets identical helpers. Any shell other than `zsh` or `bash` is rejected with a non-zero exit.

---

## `csl version`

Print the version string.

### Synopsis

```sh
csl version
csl version -o json
```

Plain output is the bare version token — the cross-tool convention sibling tools follow, so ralph and status can probe any of them for the build they are running. `-o json` prints the full build metadata object, every key present and `""` for anything unknown:

```json
{
  "version": "98b59d9",
  "commit": "98b59d992678fdf3b67f3e32911fae98d73165b2",
  "tag": "csl/v0.8.0",
  "build_time": "2026-08-13T19:47:44Z"
}
```

The four values are injected at build time from `buildinfo.mk` at the repo root, which links them into `github.com/mad01/thismoon/buildinfo`. `make build` and `make install` set all four; a `go install` build with no ldflags falls back to the vcs stamps the Go toolchain records.
