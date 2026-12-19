# ADR-0057: humanizer's CLI JSON output and its MCP results share one shape

**Date:** 2026-08-27
**Status:** Retired

`tools/humanizer` left this repository for its own, and this decision moved
with it: it is now `humanizer ADR-0001` in the
[mad01/humanizer records](https://github.com/mad01/humanizer/tree/main/docs/adr).
Nothing here implements it any more.

**Scope:** `tools/humanizer/internal/cli`, `tools/humanizer/internal/mcpserver`,
and the payload types in `tools/humanizer/internal/rules`, `internal/voice`
and `internal/narrative`. Recorded from the code on 2026-12-06; the decision
is older.

## Context

humanizer has two front ends over the same internal packages: the CLI and
the MCP server (`tools/humanizer/architecture.md`). Several CLI commands
have a `--json` flag, and for each of them an MCP tool does the same job.

Until 2026-08-27, `humanizer detect --json` printed a bare array of
findings, while `humanizer_detect` returned an object. On that day the CLI
moved to the MCP payload and took its summary type from `rules.Summary`.
The narrative rubric (2026-08-31) and `humanizer_scan_go` (2026-09-01)
followed the same rule when they were added. The statistical finding has
used the vale finding's field names since humanizer came into this repo on
2026-07-07.

The alternatives were not recorded.

## Decision

- A CLI command's `--json` output is the object the matching MCP tool
  returns:
  - `detect --json` and `humanizer_detect` return `findings`, `summary` and
    `engine`. With `--statistical` the CLI matches
    `humanizer_detect_statistical`, which adds `profile`.
  - `ste --json` prints the `humanizer_detect` shape plus the `profile`
    that ran.
  - `narrative --json` and `humanizer_narrative_rubric` both return
    `narrative.Rubric`.
- Where both front ends can use one Go type, they do: `rules.Summary` for
  every summary (a total plus counts by severity, by category and by rule),
  and `narrative.Rubric` for the rubric.
- Every finding uses the same JSON names for the fields the kinds share:
  `rule_id`, `rule_name`, `category`, `severity` and `message`. A vale
  finding adds `line`, `column`, `match` and `link`. A statistical finding
  adds `metric`, `value` and `threshold`.
- `humanizer_scan_go` reports each file's findings in the shape that
  `humanizer_detect` and `humanizer_detect_file` return.

The code gave the reason in four comments. The CLI and the MCP server stay
interchangeable, and their results cannot drift apart. An MCP client can
fold statistical and vale findings into one list. Findings from the three
span tools are interchangeable.

## Consequences

- The finding types are declared twice with the same JSON tags:
  `rules.Finding` beside the MCP `detectFinding`, and `voice.StatFinding`
  beside the MCP `statFinding`. No test compares them, so a field added on
  one side has to be added on the other by hand.
- What would make the decision worth revisiting was not recorded.
