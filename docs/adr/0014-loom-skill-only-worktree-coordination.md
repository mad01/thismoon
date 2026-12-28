# ADR-0014: worktree coordination is skill-only; git is the state store

**Date:** 2026-09-01
**Status:** Retired

`skills/loom` left this repository for mad01/skills, and this decision moved
with it: it is now `skills ADR-0014`, under the same number, in the
[mad01/skills records](https://github.com/mad01/skills/tree/main/docs/adr).
Nothing here implements it any more.

**Scope:** `skills/loom` (replaces `skills/commit-pipeline`). Decided in
PR #51.

## Context

commit-pipeline serialized commits because every session shared one working
tree: requesters queued request files under `~/.commits/` and one committer
session landed them with exact staging. Git worktrees dissolve the shared
tree (each session commits freely in its own worktree), and the remaining
coordination problem is merge order. The open question was whether that
coordinator should be a skill, a CLI tool, or a service with a store.

## Decision

Skill-only. The coordinator is a role (the weaver) plus conventions, and
every piece of coordinator state is derived from git at the moment it is
needed. That means `git worktree list` for what exists, `git status` for
what is in flight, `git log <default>..branch` for what is ready, `git branch
--merged` for what is done. There is no store, no queue, no daemon, and no
port.

Two things drove it. The platform has no lock, lease, or queue primitive,
deliberately: wire's non-goals refuse queue semantics and work routing, and
worklog's remote assumes a single writer. A coordinator service would have
introduced the first one for a workflow that a role covers. And the
decision is cheap to revisit. Because the model defines state as
derived-from-git, a later CLI or service would automate the same derivation
rather than migrate a store. So nothing about going skill-first is load-
bearing if real complexity (cross-machine looms, enforced ordering) ever
shows up.

## Consequences

- Nothing enforces the weaver's exclusivity. Two sessions both weaving is a
  convention violation the skill warns about, not a blocked action, which is
  acceptable for the same reason the committer role was never enforced.
- The `~/.commits/` queue and its request-file format are gone entirely.
- Tooling that assumes one checkout per repo (belt's path-matched write
  guard, kof's absolute-path pins, `suspenders history clean`) is
  documented as known friction in the skill rather than fixed as part of
  this change.
