# MCP reference

`csl mcp` is a [Model Context Protocol](https://modelcontextprotocol.io) stdio server bundled into the `csl` binary. It exposes the same search, repo, and file-read functionality as the cobra subcommands, but as typed MCP tools that Claude Code (and other MCP clients) can call directly.

There is no persistent server. The MCP client spawns `csl mcp` as a subprocess per session, pipes JSON-RPC 2.0 over stdin/stdout, and the process exits when stdin closes.

## Register

```sh
claude mcp add --scope user csl -- csl mcp
claude mcp list
```

Expected:

```
csl: csl mcp - ✓ Connected
```

The registration stores the command name (not an absolute path), so `csl` must be on the `PATH` of whatever process launches Claude Code. A Claude Code launched from the Dock does not run your shell's mise activation; when csl came from mise, register the shim instead: `claude mcp add --scope user csl -- "$HOME/.local/share/mise/shims/csl" mcp`. `--scope user` registers the server for every project; without it Claude Code registers csl for the current directory only.

## Tools

Nineteen tools are registered, grouped into five areas. The areas are `csl_repo_*` for repo management, `csl_search` / `csl_search_multi` / `csl_semantic_search` / `csl_hybrid_search` / `csl_docs_search` / `csl_count` / `csl_query_validate` for search, and `csl_ask` for questions over the files a search selects. The last two are `csl_read` / `csl_ls` / `csl_outline` / `csl_show_file` / `csl_index_info` for file reads and info, and `csl_doctor` for diagnosing csl itself. `csl_semantic_search` and `csl_hybrid_search` are registered only when `semantic.enabled` is true in `config.yaml`. `csl_docs_search` has its own gate: it is registered only when `semantic.docs.enabled` is true (default `false`) and `semantic.docs.sources` lists at least one source, whatever `semantic.enabled` says. With all three off the server advertises the other sixteen.

`csl_search`, `csl_read`, `csl_repo_lookup`, and `csl_repo_info` set `_meta["anthropic/alwaysLoad"]: true`, so Claude Code loads their schemas at session start instead of deferring them behind tool search. `csl_ask` sets it too when a worker resolved as `csl mcp` started, so its advice to pick it over a whole-file read is in view before the first read. With no worker configured, or a config that fails to load, `csl_ask` stays registered but deferred, since every call would fail.

| Tool | Purpose |
|---|---|
| [`csl_repo_lookup`](#csl_repo_lookup) | Resolve a repo name to its local checkout path |
| [`csl_repo_info`](#csl_repo_info) | Git and index health for a repo, plus a suggested action |
| [`csl_repo_health`](#csl_repo_health) | Fleet-wide sweep for uncommitted or unpushed work |
| [`csl_repo_pull`](#csl_repo_pull) | `git pull --ff-only` with safety checks |
| [`csl_repo_reindex`](#csl_repo_reindex) | Rebuild the zoekt index for a single repo |
| [`csl_search`](#csl_search) | Search code by exact text or regex (lexical) |
| [`csl_search_multi`](#csl_search_multi) | Run up to ten independent `csl_search` queries in one call |
| [`csl_ask`](#csl_ask) | Answer a question over the files a search selects, with a hosted worker model |
| [`csl_semantic_search`](#csl_semantic_search) | Search code by meaning (vector embeddings) |
| [`csl_hybrid_search`](#csl_hybrid_search) | Fuse lexical and semantic results with Reciprocal Rank Fusion |
| [`csl_docs_search`](#csl_docs_search) | Search the configured docs sources' markdown by meaning |
| [`csl_count`](#csl_count) | Count matches, optionally grouped by repo or language |
| [`csl_read`](#csl_read) | Read a file from a named local repo |
| `csl_ls` | List files and directories in a repo (contract in the service CLAUDE.md) |
| [`csl_outline`](#csl_outline) | Rank a repo's or a directory's definitions by cross-file references |
| [`csl_show_file`](#csl_show_file) | Open a file section in the web UI for the user to look at |
| `csl_index_info` | Index-wide health in one call (contract in the service CLAUDE.md) |
| [`csl_query_validate`](#csl_query_validate) | Validate a zoekt query and return its parsed tree |
| [`csl_doctor`](#csl_doctor) | Run the `csl doctor` checks and return the report as JSON |

### `csl_repo_lookup`

Resolve a repo name, or its catalog identity, to its absolute local checkout path.

**When to call:** the user mentions a repo by name and you need its path before `cd`-ing, reading, or grepping inside it. Or the user asks a question shaped like "which repos does team X own" or "what's in system Y".

**Input:**

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | no | Case-insensitive regex or substring matched against `org/repo` (e.g. `myrepo`, `mad01/.*`). Optional when `component`, `owner`, or `system` is set |
| `component` | string | no | Case-insensitive regex matched against `metadata.name` in the repo's root catalog descriptor. Only repos with a descriptor can match |
| `owner` | string | no | Case-insensitive regex matched against `spec.owner` in the repo's root catalog descriptor (e.g. `platform`, `group:default/platform`). Only repos with a descriptor can match |
| `system` | string | no | Case-insensitive regex matched against `spec.system` in the repo's root catalog descriptor. Only repos with a descriptor can match |

At least one field is required; every field that is set must match (AND). A repo with no catalog descriptor never matches `component`, `owner`, or `system`, however permissive the pattern, so `owner: ".*"` still excludes it.

**Output:**

| Field | Type | Description |
|---|---|---|
| `matches` | array | Matching repos; empty if no local checkout was found |
| `matches[].name` | string | `org/repo` name extracted from the git remote URL |
| `matches[].path` | string | Absolute filesystem path to the repo root |
| `matches[].remote` | string | Full origin remote URL (e.g. `git@github.com:mad01/csl.git`) |
| `matches[].host` | string | Hostname extracted from the remote URL (e.g. `github.com`) |
| `matches[].component` | string | `metadata.name` from the repo's root catalog descriptor; absent when the repo has none |
| `matches[].owner` | string | `spec.owner` from the repo's root catalog descriptor, as written there; absent when the repo has none |
| `matches[].system` | string | `spec.system` from the repo's root catalog descriptor; absent when the repo has none or declares no system |
| `dropped` | array | Present only when `matches` is empty: repos matching the query that the walk found under `dirs` but `index.hosts` or `hooks.post_merge.exclude` removed |
| `dropped[].name`, `.path`, `.remote`, `.host`, `.component`, `.owner`, `.system` | | The repo as discovered, same fields as a match |
| `dropped[].reason` | string | The setting that removed it, e.g. `host gh-work not in index.hosts`, `no remote (index.hosts is set)`, `excluded by hooks.post_merge.exclude` |

**Example:**

```json
// request
{"name": "thismoon"}

// response
{
  "matches": [{
    "name": "mad01/thismoon",
    "path": "/Users/you/code/src/github.com/mad01/thismoon/services/csl",
    "remote": "git@github.com:mad01/thismoon.git",
    "host": "github.com",
    "component": "csl",
    "owner": "mad01",
    "system": "thismoon"
  }]
}
```

**Find by owner or system, with no name given:**

```json
// request
{"owner": "platform"}

// response
{
  "matches": [
    {
      "name": "mad01/service-a",
      "path": "/Users/you/code/src/github.com/mad01/service-a",
      "remote": "git@github.com:mad01/service-a.git",
      "host": "github.com",
      "component": "service-a",
      "owner": "platform",
      "system": "shop"
    }
  ]
}
```

An empty `matches` with a non-empty `dropped` means csl found the checkout under `dirs` and a config filter removed it; report `dropped[].reason` to the user (and, with a shell, `csl repo --list --skipped` shows the whole list). Empty both means the repo is not checked out under any configured `dirs`, or no repo's catalog descriptor matches the `component`/`owner`/`system` filters given. Report that rather than guessing a path.

### `csl_repo_info`

Report git state and index state for a repo, plus a suggested next action.

**When to call:** before creating a branch, running `git pull`, or making edits, to confirm the working tree is clean and the index is fresh.

**Input:**

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | Case-insensitive regex or substring matched against the repo name |

**Output:**

| Field | Type | Description |
|---|---|---|
| `matches` | array | Matching repos, each with git and index state |
| `matches[].name` | string | `org/repo` name |
| `matches[].path` | string | Absolute filesystem path |
| `matches[].remote` | string | Origin remote URL |
| `matches[].host` | string | Git host |
| `matches[].branch` | string | Current git branch (or `HEAD` if detached) |
| `matches[].dirty` | bool | Working tree has uncommitted changes; unknown when `error` is set |
| `matches[].modified_files` | int | Count of modified tracked files |
| `matches[].untracked_files` | int | Count of untracked files |
| `matches[].index_stale` | bool | Zoekt index is behind the current fingerprint, or git could not tell (`error` set) |
| `matches[].indexed_at` | string | RFC3339 timestamp, or the literal string `never` |
| `matches[].action` | string | One of `ready`, `commit_or_stash`, `pull_recommended`, `needs_reindex`, `error` |
| `matches[].error` | string | Set when git could not read the repo's state, such as a git that ran past its 5 minute bound |

The `action` field encodes the decision tree:

- `error`: git did not answer within its bound, so the repo's state is unknown; `error` says which git call.
- `commit_or_stash` — the working tree is dirty.
- `needs_reindex` — never indexed, or index fingerprint does not match current.
- `pull_recommended` — indexed more than 30 minutes ago; likely behind remote.
- `ready` — everything else.

**Example:**

```json
{
  "matches": [{
    "name": "mad01/thismoon",
    "path": "/Users/you/code/src/github.com/mad01/thismoon/services/csl",
    "branch": "main",
    "dirty": false,
    "modified_files": 0,
    "untracked_files": 0,
    "index_stale": false,
    "indexed_at": "2026-04-16T12:03:44Z",
    "action": "ready"
  }]
}
```

### `csl_repo_health`

Fleet-wide git-health report: which local checkouts hold uncommitted or unpushed work. Walks every repo concurrently and compares each branch against its last-fetched upstream — no network fetch runs, so `behind` is as of the last pull.

**When to call:** before a machine switch, before a bootstrap, or as a periodic hygiene sweep. For one repo's health including index staleness, use `csl_repo_info` instead.

**Input:**

| Field | Type | Required | Description |
|---|---|---|---|
| `all` | bool | no | Include clean repos too; default returns only repos needing attention |

**Output:**

| Field | Type | Description |
|---|---|---|
| `total` | int | Repos checked |
| `attention` | int | Repos needing attention (`action != ready`) |
| `repos` | array | Per-repo git health, in discovery order |
| `repos[].name` | string | `org/repo` name |
| `repos[].path` | string | Absolute filesystem path |
| `repos[].branch` | string | Current branch (`HEAD` when detached) |
| `repos[].dirty` | bool | Working tree has uncommitted changes |
| `repos[].modified_files` | int | Count of modified tracked files |
| `repos[].untracked_files` | int | Count of untracked files |
| `repos[].ahead` | int | Commits on HEAD not on the upstream (unpushed work) |
| `repos[].behind` | int | Commits on the last-fetched upstream not on HEAD |
| `repos[].has_upstream` | bool | False when the branch has no upstream to compare against |
| `repos[].action` | string | Suggested action, see below |
| `repos[].error` | string | Git failure for this repo; the sweep continues past it |

The `action` ladder, most urgent first:

- `error` — git failed for this repo.
- `detached_head` — not on a branch.
- `commit_or_stash` — the working tree is dirty.
- `no_upstream` — the branch has no upstream; unpushed by definition.
- `diverged` — ahead and behind at once.
- `push_recommended` — unpushed commits.
- `pull_recommended` — behind the last-fetched upstream.
- `ready` — clean and synced.

The same report backs `GET /api/repo_health` and the web UI's Health page.

### `csl_repo_pull`

Run `git pull --ff-only` in a named repo, with safety checks for dirty trees and detached HEAD.

**When to call:** before creating a branch on a repo that may be behind.

**Input:**

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | Case-insensitive substring match against the repo name |
| `force` | bool | no | Pull even if the working tree is dirty or HEAD is detached |

**Output:**

| Field | Type | Description |
|---|---|---|
| `name` | string | `org/repo` name |
| `path` | string | Absolute filesystem path |
| `branch` | string | Current branch |
| `updated` | bool | `true` if HEAD moved after the pull |
| `warning` | string | Set when a safety check blocked the pull |
| `old_head` | string | HEAD before the pull |
| `new_head` | string | HEAD after the pull |

**Successful fast-forward:**

```json
{
  "name": "mad01/thismoon",
  "path": "/Users/you/code/src/github.com/mad01/thismoon/services/csl",
  "branch": "main",
  "updated": true,
  "old_head": "a1b2c3d",
  "new_head": "e4f5g6h"
}
```

**Blocked by dirty tree:**

```json
{
  "name": "mad01/thismoon",
  "path": "/Users/you/code/src/github.com/mad01/thismoon/services/csl",
  "branch": "main",
  "updated": false,
  "warning": "uncommitted changes (2 modified, 1 untracked) — use force=true to pull anyway"
}
```

The pull is always `--ff-only`. If a real merge would be needed, the underlying `git` command fails and the error surfaces to the client. It is the pull `csl sync` runs, so it refuses the same repos: one whose own git config names a program for the pull to run, such as `core.sshCommand` or a credential helper, fails before any fetch with an error that names the key and says to move it to the global git config.

### `csl_repo_reindex`

Rebuild the zoekt index for a single repo.

**When to call:** after a significant edit or checkout, when `csl_repo_info` reports `action: needs_reindex`, or when fresh results are needed before the next `csl sync` or `csl web` refresh. A search does not rebuild a stale repo.

**Locked index:** the tool takes the same sync lock as `csl sync` and the `csl web` refresh. While one of those is writing, the call returns an error naming the holder's PID and asking for a retry once it finishes.

**Input:**

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | Case-insensitive substring match against the repo name |

**Output:**

| Field | Type | Description |
|---|---|---|
| `name` | string | `org/repo` name |
| `path` | string | Absolute filesystem path |
| `reindexed` | bool | `true` if indexing succeeded |
| `duration` | string | Human-readable indexing duration (e.g. `1.234s`) |

**Example:**

```json
{
  "name": "mad01/thismoon",
  "path": "/Users/you/code/src/github.com/mad01/thismoon/services/csl",
  "reindexed": true,
  "duration": "1.234s"
}
```

Only the named repo's shards are touched. Other repos in the index are untouched. State is updated with the new fingerprint and timestamp.

### `csl_search`

Search code across locally checked-out repos using zoekt query syntax.

**When to call:** "where is X defined", "find all Y", "does any of my projects use Z", "show me every TODO in the Go code".

**Input:**

| Field | Type | Default | Description |
|---|---|---|---|
| `query` | string | — | Zoekt query |
| `repo` | string | `""` | Restrict to repo names matching this regex |
| `lang` | string | `""` | Restrict to files of this language |
| `file` | string | `""` | Restrict to file paths matching this regex |
| `output_mode` | string | `files_with_matches` | `files_with_matches` or `content` |
| `context_lines` | int | `0` | Context lines per match. Only applies to `content` mode |
| `limit` | int | `50` | Maximum number of file results |
| `offset` | int | `0` | Skip this many ranked file results before applying `limit`; the next page is `offset + limit` |
| `case_sensitive` | bool | `false` | Force case-sensitive matching; default is smart case |
| `docs` | bool | `false` | Keep the search to the markdown of the docs sources in `semantic.docs.sources`; needs no model (see below) |
| `response_format` | string | `text` | `text`, `json`, `jsonl`, `toon`, `csv`, `markdown-kv`, or `xml`; see [Response formats](#response-formats). The output examples below are the `json` form |

**Output (`files_with_matches`):**

```json
{
  "output_mode": "files_with_matches",
  "files": [
    {"repo": "mad01/thismoon", "path": "internal/mcpserver/server.go"}
  ],
  "total": 1
}
```

**Output (`content`):**

```json
{
  "output_mode": "content",
  "lines": [
    {
      "repo": "mad01/thismoon",
      "path": "internal/mcpserver/server.go",
      "line": 12,
      "column": 6,
      "text": "func New(version string) *mcp.Server {",
      "before": "...",
      "after": "..."
    }
  ],
  "total": 1
}
```

**Output (zero results):**

```json
{
  "output_mode": "files_with_matches",
  "total": 0,
  "truncated": false,
  "zero_result_hint": {
    "parsed_query": "(and substr:\"retry\" substr:\"backoff\" substr:\"jitter\")",
    "repos_searched": 45,
    "repos_discovered": 45,
    "repos_indexed": 45,
    "newest_indexed_at": "2026-09-16T10:00:00Z",
    "oldest_indexed_at": "2026-09-10T08:00:00Z",
    "term_counts": [
      {"term": "retry", "files": 37},
      {"term": "backoff", "files": 12},
      {"term": "jitter", "files": 3}
    ],
    "notes": [
      "every term matches files on its own but no file contains all 3; search retry|backoff|jitter for files with any of them, or one term with a narrower file filter"
    ]
  }
}
```

A search that matches nothing carries `zero_result_hint`: the query as zoekt parsed it with the filters folded in, how many repos the filters covered and how many of those are indexed. It also carries index age and `notes` naming known traps (`a | b`, uppercase `OR`, a query made only of parameter names such as `output_mode`). For a query with two or more AND terms it also runs one count per term (the first six) under the same filters. It reports `term_counts`, files per term, so a `0` names the term that killed the query.

**Relaxation.** When some terms match no file and others do, `csl_search` reruns once with the zero-file terms removed, same filters and limit, first page only. It returns those results with two extra fields: `relaxed_query`, the query the results come from, and `dropped_terms`. Do not add a dropped term back. Nothing is rerun when every term matches on its own (the fix is the `a|b` form, which asks a different question). The same holds when `offset` is above zero, or when more than six terms were in play; the hint says which case applies. Successful searches are unchanged: both fields are absent.

```json
{
  "output_mode": "files_with_matches",
  "files": [
    {"repo": "mad01/thismoon", "path": "kit/retry/backoff.go"}
  ],
  "total": 1,
  "truncated": false,
  "relaxed_query": "retry backoff",
  "dropped_terms": ["jitter"]
}
```

**Docs sources.** With `docs: true` the search keeps to the docs sources listed under `semantic.docs.sources` in `config.yaml`: the listed repos, the listed paths inside them, and markdown files only. These are the files [`csl_docs_search`](#csl_docs_search) searches by meaning, searched here by word, so `docs` needs no embedding model and works while `semantic.docs.enabled` or `semantic.enabled` is off and `csl_docs_search` is not registered. The other parameters still apply, and `repo`, `file` and `lang` narrow the scope further, never past it. A listed source that is not in the index (no checkout, or one a config filter drops) is named in `note`, and the other sources still answer. With no source listed the call is a tool error naming the config file, and with `worktree` set it is a tool error too: the docs sources are main checkouts. A zero-result hint under `docs` adds a note naming the sources, and its `repos_searched` counts their repos only. An untracked markdown file inside a source is found here and not by `csl_docs_search`, which lists the files git tracks.

**Repos never indexed.** A repo in the call's scope that the index never held (no entry in `state.json`) is left out of the answer, and `note` names it: `2 repo(s) in scope are not in the search index yet and are left out (acme/beta, acme/gamma); run 'csl index' to index them`. It lists up to three names and counts the rest. The tool never builds such a repo: it reads `state.json` only, runs no git and takes no lock. `csl index`, `csl sync` and the `csl web` refresh build it, and so does a `csl search` on the command line. When `zero_result_hint` already says that repos matching the filter are not in the index, `note` leaves them out. A repo with no commits (a fresh `git init`) is never named: git cannot fingerprint it, so `csl index` could not record it and the note would never clear. The tool checks for a commit by reading the repo's git files, with no git. After its first commit the note names it like any repo the index never held. A repo git refuses to fingerprint (a clone another user owns, say), which a `csl search`, `csl count`, `csl index` or `csl sync` has met and remembered, is not named either while its HEAD files stay as they were; `csl index --status` shows it as `git-refused` with git's reason. Once git can read it, `csl index` records it; a commit or checkout in it makes the note name it again. A call with `worktree` has no such note. `csl_search_multi` and `csl_count` do the same over their scope; `csl_ask` and `csl_hybrid_search` say nothing about missing repos.

**Repo discovery.** `csl_search`, `csl_search_multi`, `csl_count` and `csl_ask` share one walk of the configured `dirs` for 5 seconds, so a burst of calls walks once. A repo cloned meanwhile shows up on the first call after that.

**Malformed queries.** A query that is empty, made only of quote characters, or has an unbalanced double quote is refused before any search runs. So is one that contains an empty `""` phrase or ends in a lone backslash. The error names the problem and the fix. `csl_query_validate` reports the same shapes as `valid: false`.

**Query syntax:**

| Syntax | Meaning |
|---|---|
| `foo` | Literal substring |
| `"foo bar"` | Quoted phrase |
| `foo bar` | AND (space-separated) |
| `foo\|bar` | OR |
| `-foo` | NOT |
| `file:\.go$` | File path regex |
| `lang:go` | Language filter |
| `sym:Name` | Symbol definitions only (functions, types, methods, classes); content hits carry `kind` |
| `repo:kitty` | Repo name regex |
| `case:yes` | Case-sensitive match |

Use [`csl_query_validate`](#csl_query_validate) to debug complex queries.

### `csl_search_multi`

Run several independent `csl_search` queries in one call and get one entry per query, in the order sent.

**When to call:** two or more searches that do not depend on each other's results, such as several symbols, patterns, or repos. A search followed by a read of its top file also fits one call with `read_top_hit`. For a single query, call [`csl_search`](#csl_search).

**Input:**

| Field | Type | Default | Description |
|---|---|---|---|
| `queries` | array | (required) | 1 to 10 queries; more is refused as a tool error |
| `queries[].query` | string | (required) | Zoekt query, same syntax as `csl_search` |
| `queries[].repo`, `.lang`, `.file`, `.output_mode`, `.context_lines`, `.limit`, `.case_sensitive`, `.docs` | | as `csl_search` | The `csl_search` parameters, per query. There is no `offset`: every query reads the first page |
| `queries[].read_top_hit` | bool | `false` | Also return the first 60 lines of the query's top-ranked file as `top_hit` |
| `response_format` | string | `text` | See [Response formats](#response-formats) |

**Output:**

```json
{
  "results": [
    {
      "query": "sym:handleSearch",
      "output_mode": "files_with_matches",
      "files": [
        {"repo": "mad01/thismoon", "path": "services/csl/internal/mcpserver/tools_search.go"}
      ],
      "total": 1,
      "truncated": false,
      "top_hit": {
        "repo": "mad01/thismoon",
        "path": "services/csl/internal/mcpserver/tools_search.go",
        "lines": [{"number": 1, "text": "package mcpserver"}],
        "total_lines": 436,
        "truncated": true
      }
    },
    {"query": "retry", "error": "output_mode must be \"files_with_matches\" or \"content\", got \"lines\""}
  ],
  "truncated": false
}
```

Each successful entry carries the `csl_search` output fields for its query, including `zero_result_hint`, `relaxed_query`, and `dropped_terms`. A failing query carries only `query` and `error`, and the other entries are unaffected. A top file that cannot be read sets `top_hit_error` and leaves the search result in place. A top file outside the repo is refused the way `csl_read` refuses one.

**Repos never indexed.** As in [`csl_search`](#csl_search), over the repos of every query in the call together: the top-level `note` names them, leaving out those an entry's `zero_result_hint` already names.

**Limits.** Queries run four at a time, after one repo discovery and one daemon start shared by the whole call. When the daemon does not start, every query in the call searches in-process. Content lines and `top_hit` lines share one 300-line budget per call, the same cap one `csl_search` call has. The budget is split evenly across the entries that need lines, and what an entry leaves unused goes to the others. Within an entry the search lines come first and `top_hit` gets the rest. A `top_hit` left with no lines is dropped, and `top_hit_error` says to read the file with `csl_read`. A cut entry is marked `truncated` with `total_available`, the top-level `truncated` is set, and `note` says to rerun that query alone with `csl_search` for its full page. In `files_with_matches` mode each query's `limit` caps the file paths, and the budget does not apply.

### `csl_ask`

Answer a question over the files up to ten zoekt queries select. A hosted worker model reads the files whole and answers, so the files never enter the caller's context. Only the answer comes back, with what it read and what it cost. It is the bulk reader, and `csl ask` is its CLI form.

**When to call:** a file of 300 lines or more, or a question over several files, when only the answer is needed. Pick it over [`csl_read`](#csl_read) or a whole-file read then. For example, what a long file does, which flags each command accepts, or how each service configures retries. A named file or directory is a query such as `f:^path/to/file\.go$` or `f:^path/to/dir/`, with `repo` set to `^org/repo$` to pin the repo. Not for lines you will edit: an edit needs the real content, through [`csl_read`](#csl_read) or a ranged read. To locate code, [`csl_search`](#csl_search) is cheaper, since every `csl_ask` call is a model call.

**Input:**

| Field | Type | Default | Description |
|---|---|---|---|
| `question` | string | (required) | The question to answer from the files |
| `queries` | array of string | (required) | 1 to 10 zoekt queries, `csl_search` syntax; a malformed one refuses the call with the fix |
| `repo`, `lang`, `file` | string | `""` | Narrow every query, as on `csl_search` |
| `max_files` | int | `20` | Most files the worker reads; at most 100 |
| `max_lines` | int | `6000` | Most lines across those files; at most 20000 |
| `per_repo` | bool | `false` | Ask once per repo and join the answers under an `## org/repo` heading each |
| `response_format` | string | `text` | See [Response formats](#response-formats) |

**Output:**

```json
{
  "answer": "- `--json` (bool, default false): output as JSON. `search.go:81`\n- `--limit` (int, default 50): maximum number of file results. `search.go:89`\n...",
  "backend": "claude",
  "model": "claude-haiku-5-5",
  "corpus": {
    "files": [
      {"repo": "mad01/thismoon", "path": "tools/worklog/internal/cli/cli.go", "lines": 441},
      {"repo": "mad01/thismoon", "path": "services/csl/internal/cli/search.go", "lines": 494}
    ],
    "matched": 2,
    "read": 2,
    "lines": 935,
    "chars": 27803,
    "truncated": false
  },
  "usage": {"prompt_tokens": 16013, "completion_tokens": 726, "cost_usd": 0.0019643}
}
```

The `text` form is the answer, a blank line, and one footer line: `corpus: 2 files, 935 lines; claude/claude-haiku-5-5; $0.002`. The footer adds `, N skipped` after the lines when `corpus.skipped` is not empty, and `, truncated` when `corpus.truncated` is set. It ends with `; relaxed: <query> -> <relaxed_query>` for each query in `relaxed`. With `per_repo` the JSON also carries `per_repo`, one `{repo, answer, usage}` entry per repo in rank order. A repo whose call failed carries `error` instead of `answer`, and the call fails only when every repo failed. The answers are joined as they are, with no second model call to merge them.

**Corpus.** The queries run the way `csl_search_multi` runs them: one repo discovery, one daemon start, four at a time, each in `files_with_matches` mode with a limit of 500 files. A query whose AND terms partly match no file gets the rerun `csl_search` makes without those terms. Its files stay in the corpus, and `relaxed` lists it as `{query, relaxed_query, dropped_terms}`. The corpus is the union of the files in rank order, taking turns across queries, so every query's best match goes in before any query's tail. `corpus.matched` counts that union.

A file is read whole, never cut. One that can't go in is listed in `corpus.skipped` with the reason, and the next file takes its place. The reason is one of: more lines than the budget has left, binary, not in the checkout, or outside its repo. Reading stops once `max_files` files are in, the line budget is spent, or 50 files were skipped. `corpus.read` counts the files sent. `corpus.truncated` is true when matching files were never considered, or when a query's search stopped at 500 files. The worker sees each file as `org/repo/path` with numbered lines and cites `path:line`, sometimes by the bare file name. `corpus.files` names the repo and full path to read with `csl_read`.

**Worker.** The `ask` keys of `config.yaml` pick it: `ask.backend` forces `litellm`, `claude` or `openrouter`, and empty auto-selects a LiteLLM proxy when `LITELLM_BASE_URL` is set, then the `claude` CLI on `PATH`, then OpenRouter when `OPENROUTER_API_KEY` is set. `ask.model` defaults to `claude-haiku-5-5` and `ask.effort` to `low`. `cost_usd` is the list price of the reported tokens with no cache discount, and zero for a model the price table does not know.

**Errors, none of which makes a model call:** an empty question, no queries or more than ten, a malformed query, or a cap out of range is refused first. With no worker configured, the error names what to set. When no query matches a file, the error carries each query's zero-result hint, the same diagnosis `csl_search` gives. When no matching file could go into the corpus, the error names the first few skipped and why.

### `csl_semantic_search`

Find code by meaning across locally checked-out repos using vector embeddings. This is the counterpart to [`csl_search`](#csl_search): lexical search matches exact text and regex, semantic search matches intent. So it finds synonyms and paraphrases of a description even when the words don't appear in the code.

**When to call:** you don't know the exact symbol or wording — natural-language questions like "where do we retry failed HTTP requests" or "code that parses config files". Reach for `csl_search` instead when you know the literal string, symbol, or pattern.

**Input:**

| Field | Type | Default | Description |
|---|---|---|---|
| `query` | string | — | Natural-language description of the code you want |
| `repo` | string | `""` | Restrict to repo names containing this substring |
| `lang` | string | `""` | Restrict to a single language |
| `k` | int | `10` | Maximum number of results |
| `expand` | int | `0` | Extra source lines above and below each matched chunk |

**Output:**

```json
{
  "available": true,
  "hits": [
    {
      "repo": "mad01/thismoon",
      "path": "internal/queue/queue.go",
      "lang": "go",
      "kind": "function",
      "start_line": 88,
      "end_line": 121,
      "score": 0.742,
      "snippet": "func (q *Queue) reindexWithRetry(...) { ... }"
    }
  ]
}
```

`score` is cosine similarity in `[0, 1]`; higher is closer. `kind` is the chunk kind (`function`, `method`, `struct`, …).

**When the index is not built:**

```json
{
  "available": false,
  "note": "semantic index not built — run: csl index --semantic-all"
}
```

The tool returns `available: false` with a `note` rather than an error, so a missing index degrades gracefully. Build it with `csl index --semantic-all` (needs Ollama running with the embedding model pulled — `ollama pull unclemusclez/jina-embeddings-v2-base-code:f16`). See [configuration](configuration.md#semantic-search) for enabling semantic search in the daemon.

### `csl_hybrid_search`

Find code by fusing lexical (zoekt) and semantic (vector) results using Reciprocal Rank Fusion (RRF). This is the counterpart to using [`csl_search`](#csl_search) and [`csl_semantic_search`](#csl_semantic_search) separately: RRF merges their ranked lists so files present in both lists outrank files topping only one.

**When to call:** the default when you want both exact-match safety and meaning-based recall. Use `csl_search` when you know the literal string or pattern; use `csl_semantic_search` for purely natural-language queries; use `csl_hybrid_search` when either could find relevant code.

**Input:**

| Field | Type | Default | Description |
|---|---|---|---|
| `query` | string | — | Query string; interpreted as both a zoekt pattern and a natural-language description |
| `repo` | string | `""` | Restrict to repo names containing this substring |
| `lang` | string | `""` | Restrict to a single language |
| `limit` | int | `50` | Maximum number of fused results |
| `rrf_k` | int | `60` | RRF constant k (Cormack et al. 2009) |
| `expand` | int | `0` | Extra source lines above and below each matched chunk |

**Output:**

```json
{
  "semantic_available": true,
  "hits": [
    {
      "repo": "mad01/thismoon",
      "path": "internal/queue/queue.go",
      "score": 0.032,
      "lex_rank": 1,
      "lex_line": 88,
      "lex_text": "func (q *Queue) reindexWithRetry(...) {",
      "sem_rank": 3,
      "sem_start": 88,
      "sem_end": 121,
      "sem_score": 0.742,
      "snippet": "func (q *Queue) reindexWithRetry(...) { ... }"
    }
  ]
}
```

`score` is the fused RRF score (`sum of 1/(k+rank)` over the lists the file appears in). `lex_rank` and `sem_rank` are the per-backend positions (omitted if the file did not appear in that backend). `sem_score` is cosine similarity from the semantic backend.

**When the semantic index is not built:**

```json
{
  "semantic_available": false,
  "hits": [...],
  "note": "semantic index not built — run: csl index --semantic-all; returning lexical results only"
}
```

The tool degrades to lexical-only rather than returning an error, matching the behaviour of `csl hybrid` on the CLI.

### `csl_docs_search`

Search the docs index by meaning: the markdown of the repos and folders `semantic.docs.sources` lists (standards, decision records, runbooks), split into sections. Off by default: registered only when `semantic.docs.enabled` is true and that list names a source. See [semantic search](semantic.md#the-docs-index).

**When to call:** a question whose answer is written down in prose, such as "what is our rule for retries" or "why did we pick this database". It never sees code: for exact words or code use `csl_search`, for exact words in the same sources `csl_search` with `docs: true`, and for code by meaning `csl_semantic_search`.

**Input:**

| Field | Type | Default | Description |
|---|---|---|---|
| `query` | string | (required) | A question or topic in plain words |
| `limit` | int | `10` | Maximum number of files |
| `repo` | string | `""` | Case-insensitive regex or substring matched against the source's `org/repo` name |
| `path` | string | `""` | Repo-relative folder or file, such as `docs/adr/`: a folder matches the files under it (not `docs/adr-old/`), a file matches itself |

**Output:**

```json
{
  "available": true,
  "files": [
    {
      "repo": "acme/standards",
      "path": "reliability.md",
      "score": 0.71,
      "sections": [
        {
          "heading": "Reliability > Retries",
          "start_line": 42,
          "end_line": 60,
          "score": 0.71,
          "snippet": "Retry with backoff, at most three times, and only idempotent calls."
        }
      ]
    }
  ]
}
```

Files come back best first, ranked by their best section. Several hits in one file collapse under it, up to three sections each, best first. `heading` is the trail of headings that hold the section. `snippet` is the start of the section's text on one line; read the full section with `csl_read` and the line range.

**When the index is not built,** or every store was built with another model or pin, the tool returns `available: false` with a `note` naming `csl index --docs`, not an error. With `semantic.docs.model_sha256` set, a store built under that pin, and a model file that does not match the pin, the call is a tool error starting `docs model pin:`, and the question is never embedded. When some sources are built and others are not, the results come back with a `note` naming the ones left out. The text form prints a `repo/path score=0.71` header per file, then each section as `START-END SCORE Heading > Trail` with its snippet indented below, and an `N files` trailer.

**It keeps csl's own docs index up to date.** Before it ranks, the call hashes the tracked markdown of each source it searches. It embeds up to 5 files changed since the build, 48 KB together, and drops removed ones: about 0.4 s per median note, and about 3 s at most. With a model pin set, the first embed waits for a fresh hash of the model file, about 0.25 s for the default model when the file is in memory. The check and the embeds run with no lock held. The call takes the sync lock that `csl index --docs` and `csl sync` hold only to read the store again, merge and save, about 50 ms for a store of 389 notes. With more changed, one file over 48 KB, or the model not ready, it embeds none of them and answers from the store as built, still dropping removed files. With the lock held by another writer, it answers from what it embedded without saving it. In each case the `note` says `N file(s) changed since the build: run csl index --docs`, the files the index still lacks. A file the model refuses is not sent again until its text changes; it counts in the note, and the next build tries it. The call never fails on the refresh, and a store is saved whole or not at all. It writes nothing but csl's own index, the way `csl_search` builds a worktree's index on demand, so it keeps `readOnlyHint`. Two calls at once are safe: in one server they take turns and embed each file once. See [how a search stays fresh](semantic.md#how-a-search-stays-fresh).

### `csl_count`

Count matches across locally checked-out repos, optionally grouped.

**When to call:** cross-repo tallies like "how many TODOs across my Go projects" or "which language has the most calls to `fmt.Errorf`".

**Input:**

| Field | Type | Description |
|---|---|---|
| `query` | string | Zoekt query (same syntax as `csl_search`) |
| `repo` | string | Restrict to repos matching this regex |
| `lang` | string | Restrict to files of this language |
| `group_by` | string | `repo`, `language`, or empty for a single total |
| `docs` | bool | Keep the count to the markdown of the docs sources in `semantic.docs.sources`; needs no model (see below) |

**Output:**

```json
{
  "total": 142,
  "groups": [
    {"group": "mad01/thismoon", "count": 87},
    {"group": "myorg/service-a", "count": 55}
  ]
}
```

`groups` is empty when `group_by` is not set.

**Repos never indexed.** As in [`csl_search`](#csl_search): the count leaves them out, builds nothing, and `note` names them.

**Docs sources.** With `docs: true` the count keeps to the files `csl_search` with `docs` searches, by the same rule: the listed repos, the listed paths inside them, markdown files only. It needs no embedding model and works while `semantic.docs.enabled` is off. `repo` and `lang` narrow the scope further, never past it. A listed source that is not in the index is named in `note`, and the other sources still count. With no source listed, or with `worktree` set, the call is the tool error `csl_search` gives.

### `csl_read`

Read a file from a named local repo by repo name and relative path.

**When to call:** you already know which repo holds a file and want a specific line range without first resolving the absolute path via `csl_repo_lookup`.

**Input:**

| Field | Type | Required | Description |
|---|---|---|---|
| `repo` | string | yes | Substring match against the `org/repo` name |
| `file` | string | yes | File path relative to the repo root |
| `start_line` | int | no | First line to return, 1-based; `0` or omit for start of file |
| `end_line` | int | no | Last line to return, 1-based inclusive; `0` or omit for end of file |

**Example** (a one-line range):

```json
// request
{"repo": "thismoon", "file": "internal/mcpserver/server.go", "start_line": 12, "end_line": 12}

// response
{
  "repo": "mad01/thismoon",
  "path": "internal/mcpserver/server.go",
  "lines": [
    {"number": 12, "text": "func New(version string) *mcp.Server {"}
  ],
  "total_lines": 412,
  "truncated": false
}
```

A read with no range stops at 500 lines and sets `truncated`, and `total_lines` always gives the file's full length. A ranged read returns the range and never sets `truncated`. Page on with `start_line` and `end_line`, or ask [`csl_ask`](#csl_ask) when only an answer is needed. For a file of 300 lines or more, a whole-file read is usually the wrong call for a question. The tool description and the text-form note both say so, and the note carries a `csl_ask` call for the file, ready to copy (see [Response formats](#response-formats)).

The line scanner buffers up to 1 MB per line, so files with very long minified lines still read cleanly.

`file` must stay inside the repo: an absolute path, a `..` escape, or a symlink that resolves outside the checkout is refused.

### `csl_show_file`

Show a file section to the user: builds a deep link into the csl web UI's file-view page and opens it in the browser via `/usr/bin/open`. The page renders the section like a search match, with controls to widen the context up to the full file and a copy-local-path button. It reads the file live from disk, so `csl web` must be running.

**When to call:** the user should look at a piece of code being referenced, instead of pasting it into chat or making them hunt for the file in an editor. To read file content for yourself, use `csl_read`.

**Input:**

| Field | Type | Required | Description |
|---|---|---|---|
| `repo` | string | yes | Case-insensitive regex or substring; must resolve to exactly one repo |
| `file` | string | yes | File path relative to the repo root |
| `start_line` | int | no | First line of the section to highlight, 1-based; omit to show the whole file |
| `end_line` | int | no | Last line of the section, inclusive; defaults to `start_line` |
| `no_open` | bool | no | Return the URL without opening the browser |

**Output:**

| Field | Type | Description |
|---|---|---|
| `url` | string | The file-view URL (base from `web.base_url`, default `http://127.0.0.1:7424`) |
| `repo` | string | Resolved `org/repo` name |
| `file` | string | File path relative to the repo root |
| `local_path` | string | Absolute on-disk path to the file |
| `opened` | bool | True when the browser was opened |
| `warning` | string | Non-fatal problem, e.g. the browser could not be opened |

### `csl_outline`

Outline a repo or a directory in it: every definition the tree-sitter extractor finds, ranked by how many other files in the repo mention its name as a whole identifier.

**When to call:** the question is how a repo or a package is structured, or which types and functions matter most, before reading anything. One call replaces a run of `csl_search` and `csl_read` calls.

**Input:**

| Field | Type | Required | Description |
|---|---|---|---|
| `repo` | string | yes | Case-insensitive regex or substring matched against `org/repo`; must resolve to exactly one repo |
| `path` | string | no | Directory inside the repo whose files contribute definitions, e.g. `services/csl/internal`. Default: the whole repo. References are always counted across the whole repo |
| `kinds` | array | no | Keep only these kinds: `interface`, `struct`, `class`, `type`, `typealias`, `enum`, `namespace`, `function`, `method`, `methodSpec`, `const`, `var`, `field`, `enumerator`, `section`. Default: all but `field`, `enumerator`, and `section` |
| `limit` | int | no | Maximum symbols to return. Default 100, hard cap 500. A cut result's `next_limit` is the value to pass for more |
| `include_tests` | bool | no | Include test files (`_test.go`, `test_*.py`, `*.test.ts`, `__tests__/`, and the like). Default `false` leaves them out of both the definitions and the reference counts |
| `max_files` | int | no | Stop the walk after this many files, in path order, and mark the result truncated. Default 20000 |

**Output:**

| Field | Type | Description |
|---|---|---|
| `repo` | string | Resolved `org/repo` name |
| `path` | string | The scope relative to the repo root, `.` for the whole repo |
| `files_scanned` | int | Files tokenized for references: the whole repo minus skipped and test files |
| `symbols_total` | int | Definitions found in scope before the limit |
| `symbols_skipped` | int | Definitions in scope left out by `kinds`; present when non-zero |
| `truncated` | bool | `symbols_total` exceeds the limit, or the walk stopped at `max_files` |
| `next_limit` | int | The limit that returns every symbol, or 500 when `symbols_total` is larger; present only when the limit cut the list and was below 500 |
| `files_capped` | bool | The walk stopped at `max_files`, so definitions and counts cover the first `files_scanned` files only; present when true |
| `symbols` | array | Ranked definitions |
| `symbols[].name` | string | The defined name |
| `symbols[].kind` | string | zoekt kind, as in `sym:` search hits |
| `symbols[].parent` | string | Enclosing declaration (receiver type, class, message); absent at top level |
| `symbols[].file` | string | Defining file, relative to the repo root |
| `symbols[].line` | int | 1-based line of the definition |
| `symbols[].refs` | int | Other walked files holding the name as a whole identifier token, see below |

Ranking is `refs` descending, then kind (containers and types before functions and methods before constants and variables), then name; the sort is stable, so ties keep file order. `refs` is the number of other files holding the name as a whole identifier, counted in one tokenizing pass over the repo (never a search per symbol).

Two adjustments keep common names from crowding the top. A Go name starting lowercase is package-private, so it counts only files in its own directory. A name defined in several files with the same group of kind (types, callables, or members) shares its mentions evenly among them. A `New` defined in twelve packages splits twelve ways, while a type defined once keeps every mention. Names shorter than three characters get 0.

A cut list always says so. `truncated` is true, `symbols_total` gives the full count, and the text format ends with a line such as `truncated: showing 100 of 244 symbols; next limit=244 returns all of them`. Once the limit is 500 the line says to narrow with `path` or `kinds` instead.

Fields, enumerators, and markdown headings say little about structure and carry common names (`name`, `file`, `Overview`), so they stay out unless `kinds` names them; `symbols_skipped` counts what was left out.

The walk is the indexer's own (`search.WalkRepo`), so hidden directories outside the allowlist, generated trees, `.cslignore` matches, oversized files, and binaries stay out. The outline reads the working tree directly with no index involved.

Example, `path` = `services/csl/internal/search`, `response_format` = `text`:

```
mad01/thismoon/services/csl/internal/search/blocks.go
105 method Format (BlockLine)  refs=34
50 function Blocks  refs=13
97 method String (BlockLine)  refs=8
83 method Render (FileBlocks)  refs=6
24 struct Block  refs=4
72 struct RenderOptions  refs=3
14 struct FileBlocks  refs=1
163 method blocks (fileLines)  refs=1

mad01/thismoon/services/csl/internal/search/search.go
...

86 symbols in 7 files; 975 files scanned
```

### `csl_query_validate`

Validate a zoekt query and return its parsed tree, or a parse error with a fixing hint.

**When to call:** to debug a complex query before invoking `csl_search`, especially when regex metacharacters are involved.

**Input:**

| Field | Type | Description |
|---|---|---|
| `query` | string | The zoekt query string to validate |

**Output (valid):**

```json
{
  "valid": true,
  "parsed": "(and substr:\"foo\" file_regexp:\"\\.go$\")",
  "terms": ["foo"],
  "filters": ["f:\\.go$"]
}
```

`terms` are the top-level AND terms, each of which must match in the same file; `filters` are the atoms that only narrow (`repo:`, `f:`, `lang:`, `sym:`, `case:`, `-term`). This is the split the zero-result diagnosis in `csl_search` counts and relaxes over. A query made only of `csl_search` parameter names is valid but carries the trap in `hint`. A `sym:` term zoekt's symbol matcher cannot run, such as `sym:(Foo|Bar)+` or `sym:Foo|sym:Bar`, is `valid=false` with the fix in `hint`.

**Output (invalid):**

```json
{
  "valid": false,
  "error": "query \"\\\"\" is only quote characters",
  "hint": "put the search term itself in query; quotes are only needed around a multi-word phrase, e.g. \"retry backoff\""
}
```

The malformed shapes (empty, only quotes, unbalanced double quote, empty `""` phrase, lone trailing backslash) come back with the same problem and fix `csl_search` refuses them with. Any other parse error carries zoekt's message.

### `csl_doctor`

Run csl's self-checks and return the report as JSON: config, repos discovered, state file, index freshness, shard integrity, the search server, catalog descriptors, the `csl_ask` worker, the docs model pin, and two web-UI probes.

**When to call:** when a csl tool errors or comes back empty and you have no shell to run `csl doctor` in. It is the first thing to try before concluding that a repo or a query is at fault.

**Input:** none.

**Output:**

```json
{
  "ok": false,
  "checks": [
    {"name": "config-loads", "status": "ok"},
    {"name": "repos-discovered", "status": "skipped",
     "detail": "41 repos, 2 dropped by index.hosts (1 with no remote)"},
    {"name": "state-file-loads", "status": "ok"},
    {"name": "index-freshness", "status": "fail",
     "detail": "2 of 41 repos stale, dirty, or unindexed; the next sync or 'csl search' reindexes them, 'csl index' does it now"},
    {"name": "index-shards-valid", "status": "ok"},
    {"name": "search-server-responsive", "status": "ok"},
    {"name": "catalog-descriptors", "status": "ok"},
    {"name": "ask-backend", "status": "skipped",
     "detail": "csl_ask answers with claude/claude-haiku-5-5, effort low"},
    {"name": "docs-model-pin", "status": "skipped",
     "detail": "docs index is disabled; no model file to check"},
    {"name": "web-ui-reachable", "status": "ok"},
    {"name": "web-ui-version-skew", "status": "ok"}
  ]
}
```

A check can also come back `skipped`, which counts as a pass with something to report. A machine with no config file yet gets `config-loads` as `skipped` with the path to create in `detail`. `repos-discovered` is `skipped` with the dropped counts when `index.hosts` or the exclude list removed repos (plain `ok` when nothing was dropped, `fail` naming the filter when a loaded config discovers nothing). `index-freshness` is `skipped` on a machine with repos but no index yet. `catalog-descriptors` is `ok` with a note when no repo carries a descriptor, and `skipped` when `repos-discovered` already failed. When a repo the user expects is missing, the CLI has the detail this tool does not: `csl repo --list --skipped` lists each dropped repo with its reason. Read-only: unlike `csl doctor --repair`, the tool never rewrites state. The web-UI checks failing means `csl web` is down or out of date, not that search is broken. For the git health of the repos csl indexes, use [`csl_repo_health`](#csl_repo_health) instead.

`ask-backend` is `skipped` with the worker `csl_ask` would use in `detail`, or with what to set when none resolves, since search works without one. It fails only on an `ask.backend` or `ask.effort` value that does not exist.

`docs-model-pin` hashes the file Ollama loads for the docs model and compares it with `semantic.docs.model_sha256`. A match is `skipped` with `file sha256 <hash> matches the pin` in `detail`, so the hash is in the report; no pin is `skipped` with the digest in the file name Ollama reports; a disabled docs index is `skipped` with no model call. A mismatch (another file, or a manifest that lists a second weight file), or a check that cannot decide (a remote Ollama, a cloud model, an unreadable file, a modelfile with a second `FROM`, `ADAPTER` or `DRAFT` line, a manifest csl cannot read), is `fail`, and docs embedding stays refused until it passes. See [semantic search](semantic.md#pinning-the-model-file).

## Response formats

Every tool accepts a `response_format` parameter. The JSON examples in this document show the `json` format; the default is `text`.

Precedence: the `response_format` parameter on the call, then `mcp.response_format` in `config.yaml`, then the built-in default `text`. An unknown value in either place is an error that names where the value came from.

`text` is tool-specific. `csl_search` in `content` mode prints ripgrep `--heading` style: one `repo/path` header per file, `LINE:match` lines, `LINE-context` lines, `--` between non-contiguous groups in a file, a blank line between files, and a trailer `N lines in M files`. When the 300-line cap hits, a second trailer reads `truncated: showing N of M lines; next offset=K`. In `files_with_matches` mode it lists `repo/path` lines with an `N files` trailer. Zero results print `no matches` followed by the hint lines, including `files per term: retry=37, jitter=0` when term counts ran. A relaxed result opens with `relaxed: dropped 'jitter' (0 files); showing results for `retry backoff`` and a blank line, then the normal listing. `csl_search_multi` prints each entry under a `=== query N/M: <query>` header, then `error: ...` or that query's `csl_search` text, then `top hit:` and the `csl_read` text when `read_top_hit` was set. A top hit that stops short of its file ends with `truncated: read the rest with csl_read`, since `csl_search_multi` takes no line range. A closing `note:` line appears when the shared line budget cut an entry. `csl_hybrid_search` and `csl_semantic_search` print a header per hit (path, line range, score) and then the raw snippet. `csl_read` prints `LINE:text`. A capped read ends with a `truncated:` note: page on with `start_line`/`end_line`, or a `csl_ask` call for the file, ready to copy. The call's `f:` query and `repo` are the file's path and repo, escaped and anchored. It adds `max_lines` when the file runs past the default of 6000 lines. A file over the ceiling of 20000 lines gets the paging half only, since `csl_ask` reads a file whole or skips it. `csl_ls`, `csl_count`, and `csl_doctor` print one short line per entry. Every other tool falls back to `markdown-kv`.

`csl_search` with `output_mode: "content"` and `context_lines: 1`:

```
mad01/thismoon/services/csl/internal/cli/mcp.go
24-	cmd := &cobra.Command{
25:		Use:   "mcp",
26-		Short: "start the MCP stdio server",
--
55-func runMCP(_ *cobra.Command, _ []string) error {
56:	server := mcpserver.New(buildinfo.Get().Version)
57-	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {

mad01/thismoon/services/csl/claude_md_test.go
77-	serverTransport, clientTransport := mcp.NewInMemoryTransports()
78:	serverSession, err := mcpserver.New("test").Connect(ctx, serverTransport, nil)
79-	if err != nil {

mad01/thismoon/services/csl/docs/architecture.md
61-1. Claude Code spawns `csl mcp` as a subprocess and sends an `initialize` JSON-RPC message over stdin.
62:2. `internal/mcpserver.New()` registers fifteen `csl_*` tools against the `modelcontextprotocol/go-sdk` server.
63-3. A `tools/call` for `csl_search` lands in `handleSearch`, which follows the same daemon-first-then-fallback pattern as the CLI (minus the stderr progress output).

4 lines in 3 files
```

The last two lines of a `csl_read` with no range on a file of 843 lines:

```
500:}
truncated: read more with start_line/end_line, or ask csl_ask(question: "<what you need from it>", queries: ["f:^services/csl/internal/mcpserver/render_text\\.go$"], repo: "^mad01/thismoon$") when you only need an answer
```

`json` is the structured object each tool section above documents, byte for byte what the tools returned before `response_format` existed. Ask for it from a client that parses results.

`jsonl` puts the metadata object on the first line (every field except the main record array), then one compact JSON record per line.

`csv` prints `# key: value` metadata lines, then an RFC 4180 table of the main record array. A nested value goes into its cell as a JSON string.

`markdown-kv` prints `key: value` lines, with a `## field (N)` section per record array. It is also what `text` falls back to for tools without a renderer of their own.

`xml` wraps the result in a `<result>` root; arrays become repeated `<item>` children.

`toon` is Token-Oriented Object Notation (TOON), produced by the gotoon encoder. Flat records come out as a table.

`text` is the default because Claude Code forwards only the structured content to the model when a result carries both structured content and text. The non-JSON formats therefore return a single text block and no structured output. Measured on 21 content hits across 13 files, `text` was 38% smaller than `json` at `context_lines: 0` and 20% smaller at `context_lines: 2`; TOON saved 29%. YAML was rejected because it came out larger than `json` once context lines were included. The parameter follows Anthropic's tool-writing guidance, which recommends a `response_format` switch so the agent picks the verbosity per call.

## Troubleshooting

**`claude mcp list` shows `csl: csl mcp - ✗ Failed to connect`**
Run `which csl` in the same shell that launched Claude Code. If the binary is not on `PATH`, either fix `PATH` or pass an absolute path: `claude mcp add --scope user csl -- /Users/you/code/bin/csl mcp`.

**First `csl_search` takes tens of seconds**
The first call after a clean install triggers an initial zoekt index build. Subsequent calls reuse the daemon's mmap'd shards and return in hundreds of milliseconds. Pre-warm with `csl search foo` from a terminal before starting Claude Code.

**`csl_search` returns empty for a query that should match**
Run `csl doctor` and check the index state. If a repo is missing or stale, run `csl index --all` or call [`csl_repo_reindex`](#csl_repo_reindex) for the specific repo. Validate the query with [`csl_query_validate`](#csl_query_validate) to rule out a syntax error.

**`csl_repo_lookup` returns empty for a repo that exists**
The checkout is not under any directory listed in the config file's `dirs`. Either clone it there or add the parent directory.
