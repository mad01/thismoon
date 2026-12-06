# ADR-0054: present's local processes share one workdir and lock a page's directory to write it

**Date:** 2026-10-16
**Status:** Accepted

**Scope:** `services/present`: the filesystem page store
(`internal/store/lock.go` and the writes in `internal/store/store.go`),
the writers of that store in `internal/cli`, `internal/server`,
`internal/mcpserver` and `internal/sharedclient`, and the workdir flags in
`internal/cli/root.go` and `internal/cli/mcp.go`. Recorded from the code
on 2026-12-06; the decision is older.

## Context

present runs locally as separate processes over one store. `present
serve` serves HTTP. `present mcp` is a stdio MCP server that a client
starts per session, and it never serves HTTP. CLI commands such as
`present rerender`, `present progress` and `present share` run on their
own. The workdir is the entire coupling between serve and the MCP
server: neither calls the other. That lets the MCP server run in a
no-network sandbox while its pages still appear at `present.this`
(`architecture.md`, `why.md`). The shared workdir was already in the
code when present was imported on 2026-07-05.

Two facts follow from it. A process that resolves another workdir
writes pages that nothing serves. And several processes can write one
page at the same time. The MCP server updates pages, and `present
rerender` and `present share` write them from the CLI. #221
(2026-10-16) added section patches and progress reports to serve,
`present progress` to the CLI and `present_patch_section` to the MCP
server, and with them the lock. Before #221 the filesystem store's
update was a read-modify-write with no lock.

The alternatives were not recorded.

## Decision

- Every local process resolves the workdir the same way: `--workdir`,
  then `PRESENT_WORKDIR`, then the default `confdir.StateDir` picks
  (ADR-0011). A leading `~` is expanded in Go before any subcommand
  runs, because a value from the flag or the environment reaches Go
  without shell expansion. The recipe and the MCP sandbox wrapper both
  pass the workdir explicitly.
- `present mcp` logs its resolved workdir to stderr at start, and serve
  logs the store it opened, so a mismatch shows in the logs.
- On the filesystem store, `Edit` (and `Update`, which is an `Edit`),
  `Delete` and `SetShared` run under an exclusive `flock` on the page's
  directory. The lock belongs to the open file, not the process, and
  each call opens the directory afresh, so it orders goroutines of one
  process as well as separate processes.
- Once the lock is held, the writer checks that the page is still
  there: its path still names the locked directory and `meta.json`
  exists. Otherwise the call returns `ErrNotFound` and writes nothing,
  so a writer that waited out a `Delete` does not bring the directory
  back.
- Under the lock an edit reads the page, applies the change, and writes
  in commit order, with `meta.json` last.

## Consequences

- Two writers never lose each other's edits. `TestEditAcrossProcesses`
  runs two writer processes over one workdir and requires every edit of
  both to land.
- `Create` takes no lock: it writes a new directory under a freshly
  minted id. `SendDeckCommand` writes `deck-command.json` without the
  lock as well.
- The k8s store of a shared instance does not take this lock. Its write
  is a read-modify-write guarded by resourceVersion and retried on
  conflict (`architecture.md`).
- What would make the decision worth revisiting was not recorded.
