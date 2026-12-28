# ADR-0048: worklog scan keeps personal and internal tickets apart by the paths a session touched

**Date:** 2026-07-07
**Status:** Retired

`tools/worklog` left this repository for its own, and this decision moved
with it: it is now `worklog ADR-0001` in the
[mad01/worklog records](https://github.com/mad01/worklog/tree/main/docs/adr).
Nothing here implements it any more.

**Scope:** `tools/worklog/internal/scan` and the `scan` keys in
`tools/worklog/internal/config`: the ticket firewall of `worklog scan`.
Recorded from the code on 2026-12-06; the decision is older.

## Context

`worklog scan` digests recent session transcripts so past work can be
imported as work items. worklog knows two worlds of tickets: personal and
internal. It keeps them apart. Each session is tagged personal or internal
from the paths it touches, and its ticket ids are filtered to that world,
so the two never mix in one item (`tools/worklog/why.md`). The store
draws the same line: each machine's config names its own upstream, so
internal references stay out of the personal store.

The firewall came into this repo with worklog on 2026-07-07. That change
replaced hard-coded internal host names with a rule derived from the
path: a checkout of any host other than github.com is internal. Its
commit called this the same principle as belt's remote check of that
time. On 2026-08-29 the classification values that had been built in (a
key prefix and path markers) were removed, and the machine's config
supplies them now. A built-in guess at which prefixes and paths are
personal would misfile another machine's sessions
(`tools/worklog/why.md`).

The alternatives were not recorded.

## Decision

- There are two worlds: personal and internal. A tracker key shaped
  `TEAM-NN` is personal when its prefix is in `scan.linear_prefixes`, and
  internal otherwise. GitHub issue and pull request numbers (`#NN`, from a
  github.com URL or bare in prose) count as personal.
- A session's world comes from every path it touched: each line's working
  directory and each git checkout a tool-call path resolves to. Both
  sources count alike, with no precedence between them.
- A path is personal when it contains a `scan.personal_path_markers`
  entry. It is internal when it contains a `scan.internal_path_markers`
  entry, or when it sits in a GOPATH-style checkout whose host is not
  github.com. The host is the path segment right after a
  `scan.checkout_roots` entry, and it must contain a dot. This host rule
  is derived from the path and lists no host.
- A session that touched only personal paths is personal, only internal
  paths is internal, both is mixed, and neither is unknown.
- Tickets are filtered to the world. Personal keeps personal keys and
  `#NN` numbers. Internal keeps internal keys. Mixed and unknown keep all
  of them, for a person to file during backfill.
- The three classification lists (`linear_prefixes`,
  `personal_path_markers`, `internal_path_markers`) have no built-in
  values. The machine's real values ship in the consuming repo's config
  overlay (ADR-0006). Only the path-shape keys (`checkout_roots`,
  `repo_path_markers`) have defaults.

## Consequences

- With no config, no path and no key is personal. A path is internal only
  through the host rule, which runs on the default checkout root
  `/code/src/`. Every other session comes back unknown, with all of its
  tickets surfaced. Nothing is filed by another machine's guess.
- A checkout on a host other than github.com counts as internal even when
  it is personal. A session that touches only such a checkout keeps only
  internal keys, unless a personal path marker also matches it and makes
  the session mixed.
- An internal org hosted on github.com is not caught by the host rule. It
  needs an `internal_path_markers` entry.
- ADR-0015 later moved belt's internal-name guards off a github.com host
  rule to an enumerated list of public-bound repos. worklog kept its host
  rule. The two rules decide different things. Belt's rule made every
  github.com repo public-bound and exempted every other host. worklog's
  rule only adds the internal flag beside the configured markers. It
  never makes a path personal. A path that no rule matches leaves the
  session unknown, which surfaces every ticket. No record weighs worklog's
  rule against ADR-0015.
- What would make the decision worth revisiting was not recorded.
