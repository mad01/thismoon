# ADR-0050: moondb's Edit hook runs synchronously and its other hooks run asynchronously

**Date:** 2026-10-25
**Status:** Accepted

**Scope:** `services/moondb`: the hook lines that feed `moondb record`,
`internal/record`, the budgets in `facts.go`, the record ceiling in
`internal/cli/record.go`, and the readers that allow for a late record
(`internal/trace`, `internal/query`). The pi extension in
`services/moondb/pi` follows the same split. Recorded from the code on
2026-12-06; the decision is older.

## Context

Five Claude Code hook lines pipe their payload to `moondb record`:
UserPromptSubmit, PostToolUse on Edit, Write, MultiEdit and
NotebookEdit (the Edit hook), PostToolUse on Bash, Stop and
SubagentStop. The consuming repo owns the settings that register them;
`config.md` gives the lines to use. A synchronous hook holds the session
until it returns. An asynchronous one runs on its own.

`record` reads the edited file from disk, as the observed content. Edits
in one assistant message land milliseconds apart, so an asynchronous Edit
hook would read the file after the next edit had already changed it. For
the Bash line the docs say a command has already taken its time, and the
session should not wait on `record` after it. For the turn-edge and
SubagentStop lines the code says only that no session waits on them.

The Edit hook was synchronous and the turn-edge hooks asynchronous from
moondb's first commit (2026-10-25). The Bash hook came in asynchronous the
same day, and the SubagentStop hook on 2026-10-26. The alternatives were
not recorded.

## Decision

- The Edit hook is synchronous, registered with a 3 s timeout.
- UserPromptSubmit, Stop, PostToolUse on Bash and SubagentStop are
  asynchronous.
- `record` works within `RecordBudget` (200 ms) and then spools what it
  has, because the Edit hook's run is latency the session feels on every
  edit. Anything slow moves to serve.
- The asynchronous hooks, which no session waits on, get longer budgets.
  A Bash payload gets `BashBudget` (2 s) and a SubagentStop gets
  `AgentBudget` (2 s). A Stop gets `RecordBudget` plus `FlushWait` (1 s).
  Snapshots get `SnapshotBudget` (2 s) and run only in the turn-edge
  hooks.
- The CLI bounds every record run at `recordCeiling` (2.5 s), under the
  Edit hook's 3 s timeout, so the hook never reports moondb as hung.
- An envelope is stamped when its hook starts, before any read. A
  snapshot restamps its envelope once its reads are done.
- The pi extension waits for its edit and write records, up to the same
  3 s, and lets the others run on their own.

## Consequences

- Every edit waits for the `record` run. New work in `record` has to fit
  `RecordBudget`.
- An asynchronous record can land after events that came later in the
  session. A Bash hook's disk read can land after a later Edit of the same
  file. Stamped at hook start, the Bash edit still sorts before that Edit.
  It may carry the Edit's bytes in its observed read and after content;
  when the two after blobs match, the commit link goes to the newest edit,
  the Edit.
- A Bash edit can be recorded after the turn's Stop. A trace clamps a
  subagent's edit span to the turn's span. A cached trace is keyed on the
  turn's edit count, so a late edit is not hidden by an old trace.
- What would make the decision worth revisiting was not recorded.
