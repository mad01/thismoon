# repofind

Shared git repo discovery and remote parsing. This package is the common
file-tree layer under the suspenders pre-commit guard and the belt write-time
firewall. Both derive their internal-name block lists by walking checkouts,
and the two lists only agree because both tools walk and parse identically.
That agreement is the package's reason to exist: treat its semantics as a
compatibility surface, not an implementation detail.

## What it does

- `Find(dirs, excludes)` walks every directory concurrently (32 workers),
  records each git repo it hits, and returns them sorted as
  `Repo{Path, Name, Remote, Host}`. `Name` is the `org/repo` extracted from
  the origin remote; `excludes` are globs matched against that name.
- The remote comes from the config git itself reads, without running git.
  A checkout whose `.git` is a file (a linked worktree or a
  `--separate-git-dir` clone) is followed through its `gitdir:` line and
  the git directory's `commondir` file, so it gets the same name as a
  normal clone of the same remote. A directory in `dirs` that is a symlink
  is walked through, and the paths found stay spelled under it.
- A repo with no origin remote is named `parentdir/repodir`, with no error.
  A repo whose git directory or config cannot be read gets the same
  fallback name, and its read error joins the error `Find` returns next to
  the full repo list. A caller that must not miss an org (a name guard)
  can then refuse instead of matching against a short list.
- `ParseRemote` handles both remote shapes, ssh (`git@host:org/repo.git`)
  and https (`https://host/org/repo.git`), and strips the `.git` suffix.
- `IsRepo`, `InsideWorkTree`, and `ExpandHome` are the small helpers the
  consumers share.
- `GitCommand(dir, args...)` builds a git command for a tree whose
  `.git/config` someone else may have written: `-c core.fsmonitor=false
  -c core.hooksPath=/dev/null -c hook.post-index-change.enabled=false` go
  in front of the arguments and `GIT_NO_LAZY_FETCH=1` joins the
  environment. The event switch stops hooks defined in config, which
  git 2.54 and later run past `core.hooksPath`. `git ls-files` and
  `git diff --cached` start the tree's fsmonitor command without the
  first. `InsideWorkTree`, the suspenders scanner, its guard and its
  history walk run git through it.

## The name-derivation contract

Consumers turn discovered repos into blocked names the same way. Each repo
contributes its **org segment**, its **repo segment**, and its **checkout
directory basename** as three separate names, never the combined
`org/repo`. Segments are lowercased and deduplicated. suspenders applies
this in its guard (`internal/guard` in
[mad01/suspenders](https://github.com/mad01/suspenders)), belt in
`write-internal-names` (`internal/guard/writenames.go` in
[mad01/belt](https://github.com/mad01/belt), which adds a minimum-length
floor). Changing how this package walks or parses
changes both tools' derived block sets at once — which is the point, and
also the caution.

## Who uses it

Both consumers live in their own repos and import this package at a pinned
thismoon version, so a change here reaches each one with its next bump.

| Consumer | Walks | For |
|---|---|---|
| suspenders `hook install --all` | config `dirs` | which repos get git hooks |
| suspenders guard | `guard.workspace_dirs` | the internal-name block list |
| belt `write-internal-names` | `internal_names.workspace_dirs` | the same block list, at Write/Edit time |

csl deliberately does **not** use this walker. Indexing scans every checkout
on the machine often, so csl carries its own subprocess-free BFS
(`internal/repo/finder` in
[mad01/code-search-local](https://github.com/mad01/code-search-local)) that reads `.git/config` directly and
also captures the host; it imports only `ExpandHome` from here. The two
walkers agree on the shape of the result (stop at the first `.git`, follow
a `.git` pointer file to its git directory, name from the origin remote,
directory-name fallback) without sharing code — see
that repo's `docs/architecture.md`, "Repo discovery".

Everything above is walk-time discovery, run while a tool builds a name set
or an index. Per-invocation code (belt's hooks, the pre-commit script) never
walks; it resolves the repo it is standing in via the origin remote of the
nearest enclosing checkout.
