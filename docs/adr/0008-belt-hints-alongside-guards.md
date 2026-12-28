# ADR-0008: belt gains advisory hints alongside deny-only guards

**Date:** 2026-07-18
**Status:** Retired

`tools/belt` left this repository for its own, and this decision moved
with it: it is now `belt ADR-0001` in the
[mad01/belt records](https://github.com/mad01/belt/tree/main/docs/adr).
Nothing here implements it any more.

**Scope:** `tools/belt`. Decided after a 14-day audit of local session
transcripts measured how often the documented tool conventions are actually
followed.

**Amended by ADR-0024 (2026-10-16):** belt carries three concepts, not two.
The ledger joins guards and hints, recording lifecycle events with no output
at all, and `belt watch` is the one command that exits 2.

**Amended by ADR-0032 (2026-11-12):** belt carries four concepts. An allow
may answer allow at PreToolUse once every guard passed, and is off until a
config turns it on.

**Amended by PR #332 (2026-10-28):** keeper-of-facts left the repo, and
belt's kof hints went with it, `kof-assertions` included.

## Context

belt has one shape: a guard inspects a tool call before it runs and either
allows it or denies it with a reason. Every guard so far prevents something
hard to undo: a push to main, an internal name landing in a public repo.

Two new needs do not fit that shape.

The first is search-tool routing. The session audit found 518 bash commands
doing multi-file or recursive sweeps in a 14-day window, 502 of them (97%)
inside repos that csl already indexes. The interesting part is who was doing
it: subagents made 49% of all csl calls, so both subagents and main sessions
use csl heavily and still reach for `grep -r`. This is not a knowledge gap
that more documentation closes. The convention has been in CLAUDE.md, with a
grep-to-zoekt translation table, for months.

The second is keeper-of-facts (then named keep). Assertions only pay off when
a later session reads them, and in the same window 3 of 95 sessions touched
the store at all, with zero
organic queries. The store cannot earn its keep if nothing surfaces it at the
moment the question arises.

Denying was considered for both and rejected. A recursive grep in an indexed
repo returns the right answer; it costs some context and latency. Blocking it
would put a tooling preference in the same enforcement tier as a leaked
hostname, and a false positive would stall a session over a style rule. The
audit reinforced this: the behaviour is habit, not ignorance. A deny that
fires on a very common command has a much worse failure mode than the problem
it corrects.

The Claude Code hooks reference confirms PostToolUse accepts
`hookSpecificOutput.additionalContext`, delivered as a system reminder placed
next to the tool result. That is an advisory channel with no error framing,
which is what both needs want and what belt currently has no way to use.

## Decision

belt carries two concepts:

- A **guard** sits at PreToolUse and returns a denial or nil. Guards run in
  registration order and the first denial wins. Reserved for damage that is
  hard to undo.
- A **hint** sits at PostToolUse and returns advisory text or nil. Every
  enabled hint runs and their output is concatenated into one
  `additionalContext` block. A hint has no denial path in its signature, so
  it cannot block a tool call even by mistake.

Two hints ship with this decision. `kof-assertions` surfaces stored
assertions matching the subject of a csl search, and `prefer-csl` hands back
the translated zoekt query after a multi-file sweep in an indexed repo.

Both hints emit to events.this on every fire, so the effect on sweep volume
is measurable without a separate counting phase.

`updatedToolOutput` is available on PostToolUse and is deliberately not used.
Rewriting a tool's result to inject commentary makes the tool untrustworthy
and risks breaking anything that parses the output.

## Consequences

- Adding a hint means implementing the `Hint` interface, registering it in
  `hint.ForEvent`, and adding a `[hints.<id>]` toggle to the consuming repo's
  belt config overlay. Same shape as adding a guard.
- Hints default to enabled when config is missing, matching guards. The
  failure modes are not symmetric: a missing config silently disables nothing
  in either case, but an over-eager hint costs context on every matching tool
  call. So relevance gating lives in the hint rather than in the config.
- Hook registration stays machine-private in the consuming repo (ADR-0006).
  The `hooks.PostToolUse` entries are not added here.
- A hint that fires too often becomes wallpaper and stops being read, which
  is a silent failure: nothing errors, the advice is simply ignored. The
  `kof-assertions` hint caps at three assertions, dedupes per session, and
  requires the search to have hit at least one path segment below the repo
  root. If those gates prove wrong, the fix is tighter gating, not a louder
  channel.
- Subject matching runs wider than the search and narrows afterwards.
  Assertions are labelled at whatever depth the session that wrote them chose,
  usually the component (`.../services/csl`), while a search returns hits
  deeper inside it (`.../services/csl/internal/semantic`). kof matches
  subjects by prefix, so querying the hit's own subject finds nothing. The
  hint queries the repo and ranks by shared path segments, dropping anything
  that overlaps only on a generic top segment like `services`.
- belt's short description is now inaccurate wherever it says the binary is
  only a PreToolUse guard. README, CLAUDE.md, and the cobra command help all
  need to describe both concepts.

## Amendment (2026-12-06)

Recorded from the code on 2026-12-06. The pattern dates from 2026-09-08
(#81), when `publish-internal-names` became the first guard on two
events.

A guard or a hint names one event (`Event()`). One that must watch two
events is registered twice under one id, one instance per event, in
`guard.All` or `hint.All`:

- `ForEvent` keeps the two halves apart. It returns only the instances
  whose event matches the call.
- The config is keyed by id. `GuardEnabled` or `HintEnabled` switches both
  halves, and both read the same `guards.<id>` or `hints.<id>` entry.
- The guards `publish-internal-names` (bash and external-text) and
  `main-checkout` (bash and write), and the hint `em-dash` (external-text
  and bash), are registered this way.

The alternatives were not recorded.

Consequences: one config entry turns such a guard or hint on or off for
both events at once. For the two guards it also sets `mode` and
`allow_repos` for both. `belt doctor` lists the id once per event, each
line with the same enabled state.

## Amendment (2026-12-09)

A hint may run on SubagentStop (`belt hint subagent-stop`). Any
`additionalContext` there keeps the subagent running for one more turn, so
a hint on that event steers: its advice refuses the stop. ADR-0024 names
the same channel as the trap the ledger must never fall into. The ledger
still never writes; a hint that steers has its own entrypoint and its own
settings entry.

The first such hint is subagent-silent. It holds a subagent that ends its
turn while a background command it started is still running, because
nothing wakes the subagent when that command ends. The signal is the
subagent's transcript, not the wording of its last message.

The interface does not change: the hint returns advice or nil and has no
denial path. These keep a steering hint from holding a subagent for
nothing:

- It is silent when `stop_hook_active` says a stop hook already kept the
  subagent running, and it names each command once per subagent. So it
  cannot loop.
- It fails open on anything it cannot read.
- On this event `belt hint` writes nothing when the config is broken and
  recovers a panic. The config advice the other events carry, and a
  panic's exit 2, would both keep the subagent running.
