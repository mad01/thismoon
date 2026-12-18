# worklog architecture

## Overview

worklog is a tool: one Go program installed to `~/code/bin/worklog` that
keeps resumable work state for long, cross-repo tasks, keyed by ticket id or
topic. At runtime it is a short-lived CLI or an MCP stdio server
(`worklog mcp`); nothing stays running between invocations. All state is a
markdown tree under a local git repo. Every operation is a read or write of
that tree, and the tool's boundary is that directory plus (for `scan`) a
read-only pass over local Claude Code session transcripts.

## Structure

```
cmd/worklog/         entrypoint
internal/cli/        cobra command tree, including the mcp subcommand
internal/store/      the on-disk tree: store.go (root, git plumbing, List,
                     Search), item.go (Checkpoint, Load, SetStatus,
                     RepoNote), path.go (every store path, with the
                     key and repo name checks), repo.go (DetectRepo
                     from cwd)
internal/scan/       session-transcript digestion and the ticket firewall
internal/config/     optional ~/.config/worklog/config.yaml (firewall
                     strings), path override via $WORKLOG_CONFIG
internal/mcpserver/  MCP wiring (server.go, tools.go)
```

`internal/store` owns all state transitions. `internal/cli` and
`internal/mcpserver` are two thin frontends calling the same store methods,
so an agent tool call and a manual CLI run always see identical behavior.

## Data flow

Checkpoint: `worklog checkpoint <key>` (or `worklog_checkpoint`) reaches
`store.Checkpoint`. It loads the item or creates it. It detects the current
repo via `DetectRepo` (the CLI feeds it `os.Getwd()`; the MCP handler passes
an explicit `cwd` argument, since the server process runs from `/`). It then
restamps `updated`, rewrites the "Where I am" section (`replaceSection`),
prepends a "Log" entry (`prependLog`), appends a per-repo note
(`appendRepoNote`), writes the item, and git-commits the store.

Reads: `list` and `search` walk the item directories (`store.List`,
`store.Search`; search is a substring match over CONTEXT.md and repo notes,
active items first). `show` returns an item's CONTEXT.md or one repo note;
`status` rewrites the frontmatter status and commits.

Scan: `worklog scan --since 14d` runs `scan.Scan` over
`~/.claude/projects/*/*.jsonl` (root override: `$CLAUDE_PROJECTS_DIR`).
`digestFile` reduces each transcript to a compact session digest (repos,
tickets, title, per-day activity, first/last prompts). Paths come from each
line's cwd and from the checkout paths named in tool-call inputs
(`toolInputPaths`, `checkoutDir`). `classifyPath` tags the session personal
or internal from them, and `resolveTickets` filters extracted ticket keys to
that world, the ticket firewall. Output is JSON on stdout; scan never writes
to the store.

## Storage

The store root is `~/code/worklog/` (override: `$WORKLOG_DIR`), a git repo
initialized on first write. With no `remote.url` it stays local-only; with
one, the store clones from and pushes to that private upstream (see the
config reference in `worklog config --help`). One directory per item:

```
<key>/
  CONTEXT.md       frontmatter (status, ticket, topic, repos, created,
                   updated, last_cwd); body: "Where I am" + reverse-chron Log
  repos/<repo>.md  per-repo notes, created lazily
  artifacts/       optional extras (diffs, plans, links)
```

Every mutation is a git commit, so history is queryable with plain git. The
optional config file is read, never written; a missing one leaves worklog on
defaults, while one that exists and will not parse stops the command.

## Interfaces

CLI: `checkpoint`, `list`, `show`, `search`, `status`, `new`, `path`,
`scan`, `mcp`, and `version` (bare token, or the shared four-key build
metadata object with `-o json`). The build metadata is injected via ldflags
into the shared `github.com/mad01/thismoon/buildinfo` package, which also
backs the `worklog --version` flag and the MCP server's reported version.

MCP: `worklog mcp` starts a stdio server registering five tools
(`worklog_checkpoint`, `worklog_list`, `worklog_search`, `worklog_show`,
`worklog_status`); the handlers call the same store methods as the CLI.
`worklog_checkpoint` differs from its CLI twin only in taking `cwd` as an
argument for repo detection.

Config surfaces: `$WORKLOG_DIR` (store root), `--config` / `$WORKLOG_CONFIG`
/ `config.yaml` under `$XDG_CONFIG_HOME` or `~/.config` (scan firewall
strings and the store's `remote.url`), `$CLAUDE_PROJECTS_DIR` (transcript
root, used by tests). The machine-private firewall values ship as a config
overlay from the consuming repo per docs/adr/0006; the classification lists
have no built-in values, so an unconfigured worklog classifies nothing.
