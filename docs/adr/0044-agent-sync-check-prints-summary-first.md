# ADR-0044: an agent-sync check prints its one-line summary first

**Date:** 2026-10-21
**Status:** Accepted, amended 2026-12-06

**Scope:** `tools/agent-sync`: the `check` mode of every section, in
`internal/apply`, `internal/settings`, `internal/mods` and `internal/mcp`.
Recorded from the code on 2026-12-06; the decision is older.

## Context

A ralph recipe runs each section's `check` as the verify step of its sync
hook. `ralph doctor` runs a verify command, reads its stdout and stderr
together, and shows only the first line that is not empty. When the
command exits 0 it shows `verified: <line>`. On any other exit it shows the
line as a warning, with a hint to run `ralph up` (ralph,
`cmd/ralph/commands/cmd_doctor.go`).

The settings and mods scripts had a check mode. The mcp section's `check`
is new in agent-sync.

The alternatives were not recorded.

## Decision

- `check` writes nothing. Its first stdout line is a one-line summary: the
  section's in-sync line, or a line that starts with `drift:`.
- Anything else `check` prints, such as the list of changes or a `note:`
  line, comes after the summary.
- `check` exits 1 on drift.

## Consequences

- `ralph doctor` shows one line per section.
- ralph reads stderr too. A warning a check prints before its summary,
  such as a settings overlay it cannot parse or an mcp drop-in that
  overrides a server, is the line `ralph doctor` shows.
- Each `check` command's help text and the embedded `operating.md` state
  the rule as well.
- What would make the decision worth revisiting was not recorded.

## Amendment (2026-12-06)

**Check holds its warnings until the run ends.** The Consequences say a
warning printed before the summary is the line `ralph doctor` shows. That
no longer happens. In `check` mode `internal/cli/section.go` collects what
a section writes to stderr and prints it when the command returns, so the
summary is the first line of stdout and stderr read together.

Each stream's bytes stay the same as the script's (docs/adr/0043). Only the
order across the two streams changes, and `internal/cli/check_test.go`
tests that order, because the parity cases capture the streams apart.

One path is unchanged: when a check ends in an error, its held warnings
still print before the `error:` line, so a warning is the line
`ralph doctor` shows there. Reading stdout alone in ralph was not chosen,
because that would hide the `error:` line of every failed check.
