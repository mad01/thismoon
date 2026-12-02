# Web UI

`csl web` serves a localhost browser UI for code search over the same zoekt
index used by the CLI and MCP server.

```sh
csl web --port 7424     # http://localhost:7424
```

The server binds to `127.0.0.1` only — it is never exposed on the LAN. The
frontend (HTML, CSS, JS) is embedded in the binary, so there is nothing to
install or build separately.

## Pages

- **Search** (`/`): a **Lexical ⇄ Semantic** mode toggle, a query box, a
  Files ⇄ Matches view toggle, and a row of quick-filter chips. Results are
  grouped by repo, then file. Each file links to its source on the git host;
  each hit can be expanded inline to show surrounding lines. Large result sets
  are paginated: files are revealed in pages with a **Load more** button. When
  the server-side file cap is reached, a note explains the result was truncated
  and suggests narrowing the query.

- **Health** (`/health`): the fleet git-health report: every checkout's
  branch, dirty counts, and commits ahead/behind the last-fetched upstream,
  with a suggested action per repo and a copy-path button. A toggle switches
  between repos needing attention (the default) and the full fleet. Backed by
  `GET /api/repo_health`; the same report is exposed as the `csl_repo_health`
  MCP tool.
- **Refresh** (`/refresh`): the background index refresh: whether the
  periodic loop is enabled, its interval, and the last and next run. It also
  shows one row per repo with the last refresh outcome (up to date, updated,
  skipped dirty, failed, …) and when it was last indexed. A **refresh all**
  button and a per-repo **refresh** button trigger a manual pull + reindex;
  the page polls while a refresh runs. Backed by `GET /api/refresh_status` and
  `POST /api/refresh`. The loop itself lives in the `csl web` process (see
  below); repos on non-default branches or with uncommitted tracked changes
  are never pulled.
- **File view** (`/file?repo=&file=&start=&end=`): renders one file section
  like a search match. It shows numbered lines with the requested range
  highlighted and controls to widen the context stepwise or jump to the full
  file. It also has a copy-local-path button and a link to the file on its
  git host. The URL carries all state and every load reads the content live
  from disk; there is no server-side record of the view. The `csl_show_file`
  MCP tool builds and opens these links so an agent can point the user at a
  piece of code.

The Search page's empty state (no query) shows a categorized set of example queries. Each
example deep-links to the Search page (`/?q=<query>`) and runs automatically.
The examples differ by mode: lexical shows zoekt query syntax (basics, regular
expressions, boolean operators, scoping, symbol search); semantic shows
plain-language descriptions grouped by intent.

## Lexical vs semantic

The mode toggle picks the backend:

- **Lexical** (default) — zoekt: exact text and regex matching. Same index and
  query syntax as the CLI and the [`csl_search`](mcp.md#csl_search) MCP tool.
- **Semantic** — vector embeddings: matches by meaning, so a plain-language
  description finds code even when the words don't appear in it. Backed by the
  semantic index (`csl index --semantic-all`) and the
  [`csl_semantic_search`](mcp.md#csl_semantic_search) MCP tool. When the index
  is not built, the page shows a hint instead of results.

## Quick-filter chips

Below the query box, a row of chips lets you narrow the visible results without
editing the query. The model is **select-to-show**: nothing is selected by
default (all results show), and clicking a chip filters down to that group.
Click more chips to widen the selection (multi-select); click the last selected
chip to clear the filter. Each chip shows a count.

- In **lexical** mode the chips are file suffixes (Go, YAML, …) and the
  selection is applied server-side as a file-path filter on the query.
- In **semantic** mode the chips are languages, applied client-side to the
  ranked hit list. The chips appear only when the results span two or more
  groups.

The header has a light/dark theme toggle. The default is light; the choice is
remembered in `localStorage`.

## How search works

`csl web` reuses the CLI's search path: it tries the search daemon first
(auto-starting it if needed) and falls back to an in-process search when the
daemon is unavailable. A search never builds the index. A repo the index
never held is left out of the answer, and the status line under the search
box names it (`note` in the `/api/search` response). In hybrid mode the note
above the results names it (`note` in `/api/hybrid_search`). The background
refresh builds it on its next cycle (`refresh.enabled`, on by default), or
run `csl index`. A repo with no commits (a fresh `git init`) is not named,
since no build can record it until its first commit. Nor is a repo git
refuses to read (a clone another user owns, say) once csl has met it:
`csl index --status` shows it as `git-refused` with git's reason, and once
git can read it, `csl index` or the next refresh records it. See
[Architecture](architecture.md) for the daemon and index internals.

## Remote links

Each result links to the file on its git host using the `HEAD` ref, which the
host resolves to the repo's default branch:

```
https://<host>/<org>/<repo>/blob/HEAD/<file>#L<line>
```

The host and `org/repo` come from the repo's `origin` remote. Repos without a
remote render without a link.

## JSON API

The UI is backed by a small JSON API on the same port. It is convenient for
scripting and testing.

### `GET /api/search`

| Param | Default | Description |
|-------|---------|-------------|
| `q` | — | Zoekt query (required). |
| `mode` | `files_with_matches` | `files_with_matches` or `content`. |
| `repo` | — | Restrict to repos matching this regex. |
| `lang` | — | Restrict to a language (e.g. `go`). |
| `file` | — | Restrict to file paths matching this regex. |
| `case` | — | `yes` forces case-sensitive matching. |
| `limit` | `50` | Max files returned (capped at 500). |
| `context` | `0` | Context lines per hit in `content` mode (capped at 20). |

Response: matches grouped by repo and file, with `remoteURL` per hit, plus
pagination metadata:

- `total` — number of matches returned.
- `files` — number of distinct files returned.
- `limit` — the file limit applied to this request.
- `truncated` — `true` when `files` reached `limit`, meaning more files may match
  and the result set was capped. Narrow the query (or raise `limit`, up to 500)
  to see more.
- `repos` — always an array (`[]` when there are no matches).
- `note`: set when repos the index never held are left out of this answer.
  It gives their count, up to three names, and `csl index`; omitted
  otherwise. The search does not build them.

```sh
curl 'http://localhost:7424/api/search?q=func%20Walk&mode=files'
```

```json
{
  "query": "func Walk",
  "mode": "files_with_matches",
  "total": 1,
  "files": 1,
  "limit": 200,
  "truncated": false,
  "repos": [
    {
      "repo": "mad01/thismoon",
      "host": "github.com",
      "files": [
        {
          "file": "internal/repo/finder/walker.go",
          "fileURL": "https://github.com/mad01/thismoon/blob/HEAD/internal/repo/finder/walker.go",
          "matches": [
            {
              "line": 18,
              "column": 6,
              "text": "func Walk(dirs []string) ([]Repo, error) {",
              "remoteURL": "https://github.com/mad01/thismoon/blob/HEAD/internal/repo/finder/walker.go#L18"
            }
          ]
        }
      ]
    }
  ]
}
```

### `GET /api/semantic_search`

| Param | Default | Description |
|-------|---------|-------------|
| `q` | — | Natural-language query (required). |
| `k` | `10` | Max results (capped at 500). |
| `repo` | — | Restrict to repos containing this substring. |
| `lang` | — | Restrict to a single language. |
| `expand` | `0` | Extra source lines above and below each chunk (capped at 20). |

Response: a flat ranked list of hits. `available` is `false` (with a `note`)
when the semantic index has not been built.

```sh
curl 'http://localhost:7424/api/semantic_search?q=retry%20a%20failed%20request&k=5'
```

```json
{
  "available": true,
  "query": "retry a failed request",
  "hits": [
    {
      "repo": "mad01/thismoon",
      "path": "internal/queue/queue.go",
      "lang": "go",
      "kind": "function",
      "start_line": 88,
      "end_line": 121,
      "score": 0.742,
      "snippet": "func (q *Queue) reindexWithRetry(...) { ... }",
      "fileURL": "https://github.com/mad01/thismoon/blob/HEAD/internal/queue/queue.go#L88"
    }
  ]
}
```

### `GET /api/read`

| Param | Default | Description |
|-------|---------|-------------|
| `repo` | — | Repo name (substring match, required). |
| `file` | — | File path relative to the repo root (required). |
| `start` | `0` | First line, 1-based (0 = start of file). |
| `end` | `0` | Last line, 1-based (0 = end of file). |

```sh
curl 'http://localhost:7424/api/read?repo=thismoon&file=internal/cli/root.go&start=1&end=20'
```

Besides `repo`, `path`, and `lines`, the response carries `localPath` (absolute
on-disk path, home collapsed to `~`), `fileURL` (the file on its git host),
`totalLines`, and `truncated` (true when the 2000-line read cap was hit). The
file-view page builds on these fields.

### `GET /api/repos`

Lists discovered repos (`name`, `host`, `remote`), filtered by the configured
host allowlist.

### `GET /api/repo_health`

| Param | Default | Description |
|-------|---------|-------------|
| `all` | — | `true` includes clean repos; default returns only repos needing attention. |

Runs the fleet git-health sweep and returns `{total, attention, repos}` with
per-repo branch, dirty counts, ahead/behind the last-fetched upstream (no
fetch runs), and a suggested `action`. Field-level contract in
[docs/mcp.md](mcp.md#csl_repo_health) — the MCP tool returns the same shape.

### `GET /api/refresh_status`

Reports the background refresh loop (`enabled`, `interval_minutes`, `running`,
`last_run`, `next_run`, `last_error`) plus one row per repo: `name`, `path`,
the last refresh outcome (`status`, `message`, `indexed`, `refreshed_at`), and
`indexed_at` from the index state. Times are RFC3339 strings, empty when not
applicable.

### `POST /api/refresh`

| Param | Default | Description |
|-------|---------|-------------|
| `repo` | — | Refresh only this repo (`org/repo` name). Omit to refresh everything. |

Queues a manual refresh and returns `202 {"started": true}`. Returns `409`
while a refresh is already running or queued. The refresh shares the sync lock
with the `csl sync` command, so it also answers with a skipped cycle (visible
in `last_error`) when a manual sync is running in a terminal.

### `GET /healthz`

Returns `ok`. Useful for readiness checks when running as a service.

## Background index refresh

While `csl web` runs, it keeps the index current on its own. A loop wakes
every minute and, when the last full cycle is older than
`refresh.interval_minutes` (default 15), runs the same engine as `csl sync`.
It pulls every discovered repo (parallel, ff-only) and reindexes the ones
that changed. It also reindexes every repo whose index fingerprint is stale,
including the ones it does not pull, so an index-format bump heals on the next
cycle. Comparing timestamps instead of counting ticks means a Mac
waking from sleep catches up on the next wake instead of skipping a cycle.
Failed cycles back off exponentially (up to an hour) so an offline stretch
doesn't hammer remotes. Each pull is bounded by a 5-minute timeout, so a
remote that hangs (a Mac that slept mid-pull, a dropped VPN) fails that repo
instead of stalling the cycle and the sync lock. Each git that reads a repo's
state has the same 5-minute bound; a repo whose git runs past it is left as
it was for the cycle, with one warning line in the `csl web` log, and tried
again on the next.

The same safety rules as `csl sync` apply: repos on non-default branches, in
detached HEAD, with uncommitted tracked changes, or without a remote are
skipped. Both entry points take the shared sync lock
(a file lock on `search-index/.csl-sync.flock` in the state directory) before
touching anything. A manual sync waits up to 2 seconds for a running refresh,
then fails naming its PID; a refresh cycle steps aside at once while a manual
sync runs. `csl index` waits and fails the same way as `csl sync`;
`csl_repo_reindex` fails at once. Disable the loop with `refresh.enabled: false`; the
manual buttons on the `/refresh` page keep working.

Each full cycle also removes the index shards of repos that discovery no
longer returns, such as a deleted checkout or worktree.

## Running as a service

Register `csl web` with a process manager so the UI, the background refresh, and the `csl_show_file` links stay available:

```sh
t-man add --name csl-web -- "$HOME/code/bin/csl" web --port 7424
```

Give t-man the full path. It bakes the resolved command into the launchd plist, and a bare `csl` resolves to whichever `csl` comes first on PATH at add time. For a mise install use the shim, `"$HOME/.local/share/mise/shims/csl"`, which follows `mise upgrade`; the path `mise which csl` prints carries the version number and would keep the agent on the old build. After an upgrade, `t-man restart csl-web`; the web-ui-version-skew check in `csl doctor` reports when the running process is behind the binary on PATH.
