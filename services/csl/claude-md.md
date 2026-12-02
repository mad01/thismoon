## Code search across local checkouts (csl)

csl (code-search-local) keeps a zoekt index of every git checkout under its configured directories and answers searches from that index. A question that spans many repositories ("which repos call this workflow", "which services pin this library", "where is this symbol defined across the fleet") is one csl call. The same question through `grep`, `rg`, `find` or `git grep` re-walks every checkout, takes minutes of CPU, and returns more text than the answer needs. These rules hold in any workspace where csl is present, as MCP tools, as a CLI, or both.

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

### The rule

1. **Any search over more than one file goes through csl.** Pattern search, symbol lookup, "which files contain", "which repos have", counts per repo, listing a repo's files, reading a file by repo and path. csl is the default, and the filesystem tools are the fallback.
2. **Fleet-wide discovery is where csl matters most.** Ask csl before you walk directories or loop `grep` over checkouts. One CLI search piped through `sort | uniq -c` answers "which repos have this", `csl_count` with `group_by: repo` answers "how many per repo", and `csl_repo_lookup` with `owner`, `system` or `component` answers catalog questions.
3. **csl before any filesystem walk.** `find`, `ls -R`, `Glob` over a tree, `grep -r`, `rg`, `git grep` across checkouts, and scripts that walk directories are last resorts. Use them only when csl reports the repo is not indexed, or to read one or two known files.
4. **Check the repo is indexed when in doubt.** `csl_repo_lookup` (or `csl repo <name>`) resolves a name to a checkout. An empty result means csl does not index it, and plain `grep` is then correct. Say so in the answer.
5. **Plain `grep` stays fine for filtering.** Piping another command's output through `grep`, `awk` or `jq`, or checking a line in one or two known files, is filtering and needs no csl.
6. **A `belt[prefer-csl]` hint is a directive.** When a hook answers a `grep` or `find` with a ready csl command (the CLI form first, the `csl_search` call after it), run one of them next instead of another filesystem search. The hint already translated the pattern into zoekt syntax.
7. **Ask about large files; read only what you will edit.** A question over a big file or many files goes to `csl_ask` first (`csl ask` on the CLI). A cheap worker model reads the files a search selects, and only its answer reaches your context. Try it before you read: a thin answer costs one cheap call, and you can still read the region after. A ranged read is for a region you will edit, since an edit needs the real lines: `csl_outline` (or `csl outline`) for the structure, then `csl_read` or `Read` with a line range. A `belt[read-size]` hint hands over the `csl_ask` call to use, then the outline call.

### Repo discovery and freshness

- Find repos with `csl_repo_lookup` or `csl_repo_info`. Do not hunt for repo directories with `find`, `ls`, `Glob` or shell loops.
- `csl_repo_lookup` takes a `name` (case-insensitive regex on org/repo) and `owner`, `system` and `component` filters, and returns each repo's `remote` and `host`. The three filters read each repo's root catalog descriptor (`catalog-info.yaml` or `service-info.yaml`), so a repo without one never matches them. Components nested inside a monorepo are not seen; say when a count comes from root descriptors only.
- An empty lookup means the repo is not checked out locally, or sits outside csl's configured directories. Say so. Do not guess a path.
- A result with a non-empty `dropped` array means csl found the checkout but a config filter (`index.hosts` or an exclude list) removed it. Report that reason instead of calling the repo missing.
- `csl_repo_info` returns git health (branch, dirty files, index staleness) plus an `action` field (`ready`, `commit_or_stash`, `pull_recommended`, `needs_reindex`, or `error` when git did not answer). Call it before changing a repo, and before telling the user something about its current state they will act on.
- Exploring needs no pull. Say "based on the local checkout, may be behind upstream".
- Never stash, reset or discard uncommitted work on your own. On a non-default branch, ask before switching.
- Stale and clean: pull with `csl_repo_pull` (it has dirty-state safety checks) and note it. After a pull that brought commits, re-run `csl_repo_info`; the earlier read is stale.
- `csl_repo_reindex` after significant local changes so search stays current.
- `csl_repo_health` for a fleet-wide sweep of uncommitted or unpushed work across every checkout. One call, not a loop of `csl_repo_info`.
- A search answers from the index as last built: a changed repo stays as it was until `csl sync`, `csl index` or the `csl web` refresh rebuilds it, so a search may answer from an older commit. When freshness matters, call `csl_repo_info` and reindex first. `csl_index_info` reports when the index was last built.
- A repo the index never held is left out of a tool's answer, and `note` names it. The tools never build it: run `csl index` (or a `csl search` on the CLI, which builds it first). A repo with no commits is not named until its first commit, since nothing can record it before. Nor is a repo git refuses to read (a clone another user owns, say): `csl index --status` shows it as `git-refused` with git's reason; once git can read it, run `csl index`.
- **A linked worktree is not in the main index**, which holds each repo's main checkout. Working in one (under `~/.worktrees`, say), pass `worktree` with its path to `csl_search`, `csl_search_multi`, `csl_count`, `csl_read`, `csl_outline` or `csl_ask`: the call searches the worktree's own index, rebuilt when its files change, and names the repo `org/repo@branch`. On the CLI the same is `--worktree .` (or its path); without it the working directory narrows nothing, so a fleet search from a worktree still covers the fleet.

### MCP tools

- Repo: `csl_repo_lookup`, `csl_repo_info`, `csl_repo_health`, `csl_repo_pull`, `csl_repo_reindex`.
- Search: `csl_search` (`output_mode: content` for lines, `file` and `lang` to narrow), `csl_search_multi` (several independent queries in one call, one entry each; `read_top_hit` inlines the top file), `csl_count` (totals, or per repo with `group_by: repo`), `csl_query_validate`.
- Semantic: `csl_semantic_search`, `csl_hybrid_search`. They need the semantic index (`csl index --semantic-all`) and Ollama running, so reach for them only when `csl_index_info` reports `semantic.built: true`. Otherwise stay on `csl_search`.
- Docs: `csl_docs_search`, a question in plain words over the markdown of the configured docs sources (standards, decision records, runbooks). It returns files with their best sections and is registered only where `semantic.docs.enabled` is true (off by default) and `semantic.docs.sources` lists a source. Code and exact words stay on `csl_search`; `docs: true` keeps it to the same sources, by word, with no model, so it works where `csl_docs_search` is not registered.
- Read and orient: `csl_read` (file by repo and path, with `start_line` and `end_line`), `csl_ls`, `csl_outline`, `csl_show_file` (opens a section in the csl web UI for the user, so `csl web` must be running), `csl_index_info`.
- Ask: `csl_ask`, a question over the files 1 to 10 queries select. A hosted worker model reads them whole and returns only its answer, plus a footer with the corpus size and the list price. The footer also names any query it relaxed. `per_repo` answers once per repo.
- Diagnosis: `csl_doctor`. Call it before retrying a failed call.
- Tools answer in `text`. Pass `response_format: "json"` when you need the structured object.

### CLI

```sh
csl repo <name>                                   # resolve one repo to its path
csl repo --list --json                            # every indexed repo
csl repo --owner <team>                           # repos by catalog owner (also --system, --component)
csl repo --skipped                                # repos discovery dropped and why
csl index                                         # reindex stale repos
csl index --status                                # when each repo was last indexed
csl sync                                          # pull every clean repo and reindex
csl search '<query>' --repo <re> --file '<re>'    # files that match (default)
csl search '<query>' -o content -C 2 --limit 100  # matching lines with context
csl search '<query>' --limit 5000 | cut -d/ -f1-2 | sort | uniq -c | sort -rn  # matching files per repo
csl search '<query>' --worktree <path>            # one linked worktree, from its own index
csl count '<query>' --group-by repo               # how many matches per repo
csl count '<query>' --group-by repo --names       # every matching repo, one per line, no cap
csl count '<query>' --lang go --repo <re>         # one total, narrowed
csl read <path> --repo <name> --start-line N --end-line M
csl ask '<question>' -q '<query>' --repo <re>     # a worker model answers over the matching files
csl ask '<question>' -q '<q1>' -q '<q2>' --per-repo # one answer per repo
csl search '<query>' --limit 5000 | csl ask '<question>' --files-from -
csl outline <repo> [path] --kinds struct,function # definitions ranked by use
csl search '<query>' --docs                       # the docs sources' markdown, by word, no model
csl semantic docs '<question>' --path docs/adr/   # the docs sources' sections, by meaning (semantic.docs.enabled)
csl query '<query>'                               # how zoekt parsed it
csl doctor                                        # when a call errors or comes back empty
```

Every search flag is a regex, including `--repo` and `--file`. A file result prints as `org/repo/path` and a content line as `LINE:COL:text` under its file, so `cut -d/ -f1-2` yields the repo. Add `--json` to parse the output instead.

### Query syntax: zoekt, not grep

- Two space-separated terms are AND within one file. Keep it to one or two terms and narrow with filters; three or more terms usually return nothing.
- OR is `a|b` with no spaces, or lowercase `or`. Uppercase `OR` is a literal. `a | b` is three AND terms.
- Filters: `repo:<re>` (not `r:`), `f:<re>` (not `file:`; regex, not glob, so `f:\.go$`), `lang:go`, `-term` to exclude, `case:yes`.
- `sym:Name` matches definitions only (functions, types, methods, classes) and skips call sites. Use it for "where is X defined". Two names: `sym:Foo|Bar`.
- Exact phrase: `"foo bar"` on one line. Proximity: `foo.*bar`.
- A search with zero results carries a hint: how the query parsed, how many files each term matches alone, and the term to drop. Read it before retrying. A query refused with a fix means apply the fix, not resend it.
- Translation: `grep -r foo` is `foo`; `grep --include='*.go' foo` is `foo f:\.go$`; `grep -v test` is `foo -test` or `-f:_test\.go`; `grep -E 'a|b'` is `a|b`; `find . -name '*.yaml' | xargs grep foo` is `foo f:\.ya?ml$`.

Before the first query:

- Start with one distinctive term plus the filter that scopes it (`--repo`, `--file`, `--lang`). Add a second AND term only to cut noise; a third must also sit in the same file and usually returns nothing. Join alternatives as `a|b` instead.
- Pick the form by the question: a plain term for usages, `sym:Name` for where a thing is defined, `f:<name>$` for a file by name, `csl ask` for what the files say rather than where they are.
- Every term is a regex, so escape a metacharacter you mean literally: `fmt\.Errorf`, `Greet\(`, `\[\]byte`.
- A `"quoted phrase"` matches only that exact text; drop the quotes to match the words as separate AND terms.
- On a miss, the file filter is the most common over-constraint: drop it before loosening the query. Then read the hint, fix the trap it names, and `csl query '<query>'` to see the parse.

### Fleet questions, worked

- Which repos use a reusable workflow: `csl search 'uses:.*<workflow-file>' --file '\.github/workflows/' --limit 5000 | cut -d/ -f1-2 | sort -u`. The line count is the repo count.
- Which repos carry a file: `csl search 'f:(^|/)<filename>$' --limit 5000 | cut -d/ -f1-2 | sort -u`.
- Where a symbol is defined across the fleet: `csl_search` with `sym:Name` and `lang` set. The answer fits one call.
- Who owns which repos: `csl_repo_lookup` with `owner`; it reads each repo's catalog descriptor.
- A value per repo (a version, an option): `csl search '<key>' -o content --file '<re>' --limit 5000`, then pull the value out in the pipe with `grep -o` or `awk`. Do not open the files one by one.
- What many files say, not where they are (how each service sets its timeouts, what every caller passes): `csl ask '<question>' -q '<query>' --per-repo`. The answer cites `path:line`, sometimes by the bare file name; find the full path in the corpus list and read those lines before editing them.
- Ranking many candidates (every workflow, every library, every option value): one search over the common pattern, aggregated in the pipe: `csl search '<pattern>' -o content --file '<re>' --limit 5000 | grep -o '<value-re>' | sort | uniq -c | sort -rn`. Never loop one `csl_count` or `csl_search` per candidate; a hundred small calls cost more turns and tokens than one wide one.

Report fleet counts as distinct repositories, not matching files or lines, unless asked otherwise.
