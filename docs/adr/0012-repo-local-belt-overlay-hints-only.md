# ADR-0012: repo-local belt overlay is hints-only and can never deny

**Date:** 2026-08-31
**Status:** Retired

`tools/belt` left this repository for its own, and this decision moved
with it: it is now `belt ADR-0002` in the
[mad01/belt records](https://github.com/mad01/belt/tree/main/docs/adr).
Nothing here implements it any more.

**Scope:** `tools/belt`. Decided while building the commit-policy hint
(follow-up to PR #46).

## Context

The commit-policy hint made a repo property configurable only in the wrong
place. Whether a repo's main is committed to directly or via PR is decided
by the repo (thismoon went PR-only, dotfiles stays direct). But the
machine-rendered belt config (ADR-0010) is the only surface, so every
machine's rendering must enumerate other repos' policies. And a repo cannot
version its own policy next to the code it applies to.

The obvious fix, a repo-root config file belt reads, collides with what
belt is. A checked-out repo is untrusted input: any clone could carry a
config that disables `write-internal-names` or allowlists itself for main
pushes. And belt's own fail-closed rule cuts the other way: a
present-but-broken machine config denies every guarded call. So if a repo
file inherited that semantic, a malformed file in any cloned repo would
shut down the machine's tooling.

## Decision

belt reads an optional `.belt.yaml` at the root of the repo a tool call
touches, with two hard rules:

- **Hints only.** The overlay can configure hints about that repo. For
  commit-policy that is an `exclude` opt-out (or opt-in overriding the
  machine's `exclude_repos`), a replacement `protected_branches` set, and a
  `message` appended to the advice. The worst a malicious or wrong file can do is
  silence or reword a nudge. Guards never read repo-controlled files;
  loosening or tightening enforcement stays with the machine rendering.
  The loader lives in `internal/hint`, which `internal/guard` cannot import
  without a cycle, so the boundary is structural, not conventional.
- **Never deny.** A missing file is defaults, and a foreign or empty file is
  a no-op. A file that fails to parse degrades to one line of advisory
  text naming the file, the fail-visible channel a hint already has. The
  machine config's broken-config-denies-everything semantic explicitly does
  not apply to repo files.

Precedence: the machine's `hints.<id>.enabled` gate stays supreme (a
disabled hint never runs, so its overlay is never consulted). Within an
enabled hint, the repo file wins over the machine's repo lists for that
repo: local overrides global, in both directions, because both directions
are advisory.

## Consequences

- A repo declares its own commit policy in-tree and it travels with every
  clone; machine renderings keep only the machine-scoped lists.
- Repos can silence hints about themselves. Accepted: a hint suppressed by
  a repo file costs exactly what an ignored hint costs, and the guard tier
  is unaffected.
- Unknown hint ids and unknown keys in `.belt.yaml` are ignored rather
  than rejected, because a repo may target a newer belt than the machine runs.
  And nagging on every commit about keys the binary does not know would
  make upgrades noisy in the wrong direction. This inverts the machine
  config's validate-loudly rule on purpose: that rule protects the
  operator's beliefs about enforcement; a repo file carries no enforcement.
- Every hint that adopts the overlay must define which keys it reads;
  `commit-policy` is the only consumer at this decision's date.

## Amendment (2026-12-18)

A repo's `message` is one line in fact, not only by convention. belt
renders each hint as a `belt[<id>]: <text>` line, and agents read such a
line as the operator's own tooling speaking. A message that held a line
break could start a line of its own and pass for a different hint, which
is more than rewording a nudge. So the loader folds every run of white
space and control characters in `message` into one space, drops format
characters (bidi overrides, zero-width spaces), which a terminal shows as
nothing or uses to reorder text, and cuts it at 500 bytes. The advisory
line for a broken file gets the same folding, since the parse error quotes
the file, and so does the repo name the policy hints print, since it comes
from the origin url in the checkout's own `.git/config`. A repo can still
word its own nudge; it can no longer speak as another hint.

Folding each string where a hint prints it does not cover the next one a
hint adds, so `Render` also guards the whole block: a line of any hint's
text after its first that starts with `belt[`, after any leading runes
that are not visible ASCII (white space, control and format characters,
and the many others a terminal shows as nothing) and after any line break
(`\r`, U+2028 and the like), gets `> ` in front, which keeps its text and
stops it reading as a hint line. Look-alike letters (a fullwidth or
Cyrillic `belt[`) are not caught; they do not match the ASCII form agents
are told to act on.
