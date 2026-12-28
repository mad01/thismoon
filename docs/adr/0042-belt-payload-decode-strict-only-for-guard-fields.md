# ADR-0042: belt denies a hook payload it cannot decode, and only the fields guards read are strict

**Date:** 2026-10-19
**Status:** Retired

`tools/belt` left this repository for its own, and this decision moved
with it: it is now `belt ADR-0009` in the
[mad01/belt records](https://github.com/mad01/belt/tree/main/docs/adr).
Nothing here implements it any more.

**Scope:** `tools/belt/internal/hook`, the payload decode behind
`belt hook`, `belt hint` and `belt record`. Recorded from the code on
2026-12-06; the decision is older.

## Context

belt reads each hook payload as JSON on stdin. Until #232 (2026-10-19), a
payload it could not read failed open. That change made it deny instead,
for the same reason a broken config denies: no guard can check a call it
cannot see (`tools/belt/operating.md`, failure modes).

A payload carries more than the guards judge. Next to the tool name, the
tool input and the working directory, it carries the session and agent
identity, which tags events and reaches custom checks. Lifecycle events
add fields only the ledger records.

The alternatives were not recorded.

## Decision

- `belt hook` denies with `belt[payload]:` before any guard runs when
  stdin holds no JSON object, or when a field the guards read arrives with
  another JSON type. Each such deny posts a warn event under the `belt`
  source, tagged `decode_error` with the field and the type that arrived.
- The strict fields are `tool_name`, `tool_input`, `cwd`, and the
  `tool_input` keys `guardInputFields` lists per event: `command` on bash,
  `file_path`, `content` and `new_string` on write, `file_path` on read. A
  JSON null counts as absent.
- Every other field decodes leniently and can never fail the decode:
  - `session_id`, `transcript_path`, `agent_id` and `agent_type` are
    `lenientString`, which keeps a string and drops any other value.
  - The other `tool_input` keys are not type-checked.
  - The lifecycle fields sit in `recordPayload`, a separate struct the
    guard and hint paths never decode.
- A field added for anything other than a guard decision must not be able
  to fail the guard decode: it is a `lenientString` in `payload`, or it
  sits in `recordPayload`.
- `belt hint` runs the same decode over `hintInputFields`. On a failure it
  runs no hint, writes nothing, and posts the same warn event.
  `belt record` still records the event, at warn, naming the decode error.

## Consequences

- The harness builds the payload, not the model, so a retry hits the same
  deny. A deny on every call of one tool means the harness sends a shape
  this belt does not read. The way out is a belt that reads it, and until
  then unwiring that `belt hook` entry.
- A mistyped identity field never denies. It arrives empty, and on the
  record path it is dropped from the entry with no warning.
- The large-read guard (#428, 2026-11-12) reads `transcript_path` and
  `agent_id` to see whether the agent already edited the file. A mistyped
  `transcript_path` arrives empty, and the guard then passes the read.
- When `toInput` starts reading a new `tool_input` key, that key goes into
  `guardInputFields`. Without it, a mistyped value reaches the guards as
  `""`.
- What would make the decision worth revisiting was not recorded.

## Amendment (2026-12-09)

The subagent-stop hint (ADR-0008, amendment of 2026-12-09) reads two
SubagentStop fields, `agent_transcript_path` and `stop_hook_active`. They
move from `recordPayload` to `payload`, so the hint path decodes them, as
a `lenientString` and a `lenientBool` (a bool kept, any other value read
as false). The rule above holds: neither can fail the guard decode. The
ledger reads them through the `payload` that `recordPayload` embeds. A
mistyped value there is now dropped with no warning, like the identity
fields, where it used to record the entry at warn.

## Amendment (2026-12-13)

The large-read guard now judges ranged Reads too, so it reads the values
of the read event's `offset` and `limit`, not only whether they are set.
`toInput` hands the read event's `tool_input` to the guard for this. The
two keys stay out of `guardInputFields`, which checks for strings, while
both are JSON numbers. They are read leniently instead: a value that is
not a whole number of zero or more passes the Read, since the guard
cannot tell which lines it asks for. That is the guard's own rule for
what it cannot judge, as with a mistyped `transcript_path`: a wrong
refusal blocks work, a missed one costs tokens.
