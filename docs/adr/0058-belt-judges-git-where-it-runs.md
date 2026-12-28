# ADR-0058: belt judges each git command in the directory it runs in, and never guesses a directory only a shell can resolve

**Date:** 2026-12-08
**Status:** Retired

`tools/belt` left this repository for its own, and this decision moved
with it: it is now `belt ADR-0010` in the
[mad01/belt records](https://github.com/mad01/belt/tree/main/docs/adr).
Nothing here implements it any more.

**Scope:** `tools/belt/internal/guard`: the directory walk in `gitutil.go`
(`gitCommandsAt`, `walkSegments`, `resolveDir`) and the guards that read
it, plus the commit-policy and lint-policy hints in
`tools/belt/internal/hint`. Recorded from the code on 2026-12-08; the
decision is older.

## Context

A belt hook gets the command text and the session cwd. A command often
runs git somewhere else: `cd <repo> && git push`, or `git -C <path> commit`.
Judged in the session cwd, such a command is judged in the wrong repo:

- git-push-main allowed `cd <other-repo> && git push origin main` when the
  session cwd was a repo the guard exempts.
- In a loom session the session cwd is the main checkout on main, and the
  commit runs in a linked worktree on a feature branch. commit-policy read
  the branch in the session cwd, so every worktree commit drew "landed on
  main". commit-guard and git-identity had the same gap.

A `git -C` target was also kept as written. `git -C ~/repo push` named a
path git never sees, so a push to a `direct_main_repos` entry was denied
with `~/repo` and allowed with the absolute path.

belt reads the command without running a shell, and some targets only a
shell can resolve: `cd -`, a CDPATH search, a substitution, a variable.
For those, belt can guess a directory or call it unknown. Guessing the
session cwd is the bug above.

git-push-main began tracking `cd` on 2026-09-08. The commit guards and
hints moved to the same walk, and `git -C` targets gained home expansion,
on 2026-10-02 (#182). Other alternatives were not recorded.

## Decision

- One walk places every git call in a command (`gitCommandsAt`, built on
  `walkSegments`). It starts in the session cwd, follows each `cd`, `pushd`
  and `popd`, and resolves a `git -C` target against the directory it has
  reached.
- A leading `~`, `$HOME` or `${HOME}` in a `cd` or `git -C` target expands
  the way the shell would, so each spelling names the same directory as the
  absolute path. A variable the command sets once to a literal path, or to
  a path built only from variables set that way earlier, with nothing that
  could change it, is substituted first.
- A target only a shell can resolve leaves the directory unknown (`""`).
  So does a `cd` that may not have run, and a `--git-dir`, `--work-tree`
  or `GIT_DIR` that points git at another repository.
- Nothing fills an unknown directory with a guess. The session cwd is not
  used, and `gitloc.Output` returns `""` for an empty directory without
  running git in belt's own process directory.
- Each reader decides what unknown means:
  - commit-guard and git-identity fail open, as they do for any repo they
    cannot resolve.
  - commit-policy and lint-policy stay quiet.
  - publish-internal-names resolves no repo there, so it scans nothing for
    that git call.
  - git-push-main fails closed. It denies the push, unless its refspecs
    name a non-default branch outright and it sweeps no other branch.
  - git-discard counts the directory as dirty.

## Consequences

- A commit that reaches its repo only through a shell construct gets no
  check from the commit guards and no advice from the hints.
- git-push-main denies such a push. Its message asks for an absolute path,
  `~` or `$HOME` in a plain `cd` or `git -C`, or a variable set to one of
  those.
- A shell form the walk misreads places a git call in a directory the shell
  does not run it in, and that is a way past git-push-main. The tests pin
  the known forms row by row (`shellDirGaps` and `unvouchedVarCommands` in
  `gitutil_test.go`).
- A new reader of the walk chooses its own meaning for unknown, and does not
  fall back to the session cwd.
- What would make the decision worth revisiting was not recorded.
