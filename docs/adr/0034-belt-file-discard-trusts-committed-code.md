# ADR-0034: file-discard trusts a delete it cannot read in code git holds committed

**Date:** 2026-11-22
**Status:** Retired

`tools/belt` left this repository for its own, and this decision moved
with it: it is now `belt ADR-0008` in the
[mad01/belt records](https://github.com/mad01/belt/tree/main/docs/adr).
Nothing here implements it any more.

**Scope:** `tools/belt/internal/guard`, the file-discard guard. Recorded
from the code on 2026-12-06; the decision is older.

## Context

file-discard denies a delete whose path it cannot read: a variable, a
script argument, a path after a cd that may not have run. Since #554 it
also reads the code a command runs: recursive deletes in Python, Node,
Ruby and Perl scripts, and the bodies of make, npm, yarn, pnpm and just
targets. That code can take a delete's path the same ways.

The maintainer decided on 2026-11-22, in that change, to trust code git
holds committed. Why the line sits at committed code was not recorded,
and neither were the alternatives.

## Decision

- Code is trusted when git holds the file it comes from committed: the
  file lies in a work tree, not at its top or in `.git`, git tracks it,
  and `git status` lists nothing for it (no edit, staged or not, and
  neither untracked nor ignored).
- The files this covers are a script file the command runs, and a build
  target's makefile, package.json or justfile.
- In trusted code a delete whose path belt cannot read passes. A literal
  path there is still judged by the ladder, as in the command itself.
- A build target is trusted only when every file its run reads is
  trusted too: each make include and each file MAKEFILES names, each just
  import, the recipe's module file, and the `.env` a dotenv setting or
  option loads. An optional include that is not there leaves the run
  trusted. A run across workspaces needs every package.json under its
  folder committed.
- Not trusted: a file outside any work tree; a file an earlier step of
  the same command writes or edits, checked again at each step; a
  makefile from standard input or an `--eval` text, which no file holds;
  and any file while belt's environment sets `GIT_DIR`, `GIT_WORK_TREE`,
  `GIT_COMMON_DIR`, `GIT_INDEX_FILE` or `GIT_OBJECT_DIRECTORY`.
- When belt can read what an earlier step wrote (a redirect, `tee`, a
  heredoc, `cp` or `mv` of a file it reads), it judges the new body. Any
  other write leaves the body unread, and a build file changed that way
  denies. After a git command that changes the work tree (`checkout`,
  `pull`, `reset`, `stash`), the run denies when the target, or that
  step, names a delete.
- A denial in untrusted code says belt trusts such a delete only in code
  git holds committed, and names the file that is not.

## Consequences

- A committed script or build target that deletes through a path belt
  cannot read passes, whatever that path holds when it runs. A literal
  path in it is still judged.
- A build file changed in a way belt cannot read, as in
  `sed -i ... Makefile && make test`, makes every target unknown, so the
  run denies. Running the change as a command of its own first works.
- A build file written by a step that does not name it is not read, one
  of the known limits in `tools/belt/CLAUDE.md`.
- What would make the decision worth revisiting was not recorded.
