# ADR-0003: a repo's .suspenders.yaml suppresses only in a repo the user trusts

**Date:** 2026-12-18
**Status:** Accepted

**Scope:** `tools/suspenders/cmd/suspenders/commands` (`trustFor`,
`buildScanner`, `guardConfigFor`, the notice), `tools/suspenders/internal/config`
(`trusted_repos`), and `kit/secretscan` (`IgnoreChecksOnly`,
`IgnoreConfig.ChecksOnly`). Refines tools/suspenders/docs/adr/0001.

## Context

The pre-commit hook, `scan` and the history commands read `.suspenders.yaml`
from the working tree of the repo they run in. Its `rules`, `paths`,
`patterns` and `allowlist` drop scan findings with no limit:
`patterns: [""]` matches every finding, `paths: ["**"]` every file, and a
list of every rule ID every rule. Its `guard.allowlist` joins the user's
own allowlist, which filters the user's `blocked_words` as well as the
discovered repo names.

`hook install --all` puts the hook in every repo under `dirs`, clones of
other people's repos among them. So the author of a cloned repo decided
which of the user's staged secrets and blocked names passed a commit in that
clone, and suspenders said nothing. A breadth limit on the entries would not
close this: a list of every rule ID hides everything too. git records no
author for a working-tree file, so suspenders cannot ask who wrote it.

## Decision

- The user's own config names the repos whose file counts in full:
  `trusted_repos`, globs over the canonical `host/owner/repo` of the origin
  remote (`github.com/<owner>/*` for one owner). The match ignores case,
  and `*` stops at `/`. A glob that does not compile fails the config load.
- suspenders reads the remote through git, from the config that every linked
  worktree of a repo shares, so a worktree of a trusted repo is trusted.
- In any other repo, and in a repo with no origin remote, suspenders ignores
  the entries that drop a finding or a name: `rules`, `paths`, `patterns`,
  `allowlist` and `guard.allowlist`. The entries that add checks, `watch`
  and `guard.blocked_words`, apply in every repo.
- When it ignores at least one entry, a run prints one line on stderr naming
  the file and the reason. `doctor` shows the trust for the repo it checks.
- The whole file still parses and compiles in every repo. An entry suspenders
  ignores but cannot compile fails the run, as tools/suspenders/docs/adr/0001
  asks, so a broken file reads the same whatever its trust.
- A trusted repo's file works as before, with no limit on what it drops.

## Consequences

- Every repo file's suppressions, this repo's own `.suspenders.yaml` among
  them, stop counting on a machine until its config lists the repo. A commit
  they used to let through then blocks. That is a breaking change: a major
  release with an upgrade note, and the key goes into each machine's config.
- Trust is by name. A copied or extracted tree can claim any remote in its
  own `.git/config` and so get a trusted repo's treatment. This decision does
  not close that: `trusted_repos` says which names the user vouches for, not
  where a tree came from.
- The identity includes the host, unlike `exclude`, which matches `org/repo`.
  The same owner on two hosts is two entries.
