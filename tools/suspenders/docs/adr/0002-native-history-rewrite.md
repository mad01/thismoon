# Native history rewrite, not git-filter-repo

**Status:** Accepted, amended 2026-12-06

`suspenders history clean` rewrites history with its own `git fast-export | transform | git fast-import` pipeline instead of shelling out to git-filter-repo. Wrapping git-filter-repo would have meant less code and a battle-tested engine, but it drags in a Python dependency the user has to install. A standalone offline binary is the whole point of this tool. Three things contain the correctness risk of the in-house transform: a mandatory backup bundle before every rewrite, a byte-identical round-trip test on streams with no matches, and end-to-end tests. Those tests verify the secret is unreachable from any ref afterward.

## Amendment (2026-12-06)

The transform replaces strings by exact byte match, so it is case-sensitive (`bytes.ReplaceAll` in `internal/history/rewrite.go`). The guard's matcher finds a blocked name in any casing. So code that collects blocked-name matches as replacement strings dedups only by exact string, and keeps each casing as its own string:

- `history clean` with no explicit replacements collects them from a history scan, where `addBlocked` keeps every casing (`cmd/suspenders/commands/history.go`).
- The guard's working-tree check, `CheckDir`, dedups each line by exact string, so `suspenders scan` lists every casing and each can become its own cleanup replacement.

The guard's staged-diff check, `Check`, lowercases its matches and reports each name once. Its findings block a commit or print, and feed no replacement. Name collection and the guard allowlist ignore case, since one casing is enough for the case-insensitive matcher.

`TestAddBlocked_keepsDistinctCasings` and a `CheckDir` test in `internal/guard/guard_test.go` pin the rule. It came in with the import commit 2673dee8 (2026-07-07). Recorded from the code on 2026-12-06; the decision is older. The alternatives were not recorded.
