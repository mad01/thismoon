# ADR-0040: deps keeps a finding it cannot rule out and never shows a gap as a clean scan

**Date:** 2026-07-05
**Status:** Accepted

**Scope:** `services/deps`: the discoverers in `internal/discover`, the
name check in `internal/osv`, the registry check in `internal/regcheck`
and `internal/scanner`, and the surfaces that report a scan
(`internal/store`, `internal/api`, `internal/server`,
`internal/mcpserver`, `internal/cli`). Recorded from the code on
2026-12-06; the decision is older.

## Context

deps runs in the background and says something only when a package is
flagged (`services/deps/why.md`). Four of its steps can come up short
without failing the scan. They are Go reachability analysis, an Open
Source Vulnerabilities (OSV) advisory found for a GitHub Action by name
alone, a discoverer on one repo, and a registry lookup.

Go is the only ecosystem with reachability. `go list -m -json all` lists
modules no binary imports, so OSV flags advisories on code that is not
compiled in (`services/deps/CLAUDE.md`, "Import-graph reachability").

The rules came in over time:

- The reachability gate, its fail-open, and `Imported` true for every
  other ecosystem came with the service's import on 2026-07-05.
- The zero-result hint on `deps_list_flagged` came on 2026-08-22 (#176).
- Saved discovery errors came on 2026-10-20 (#245). serve had no `go` on
  its PATH, so every Go scan failed and the error reached only the log.
- Finding kinds came on 2026-10-28 (#315): malicious findings skip the
  not-compiled-in gate, and a failed OSV record fetch keeps its finding.
  The name check for GitHub Actions (#321) and the registry check (#322)
  came the same day.

The alternatives were not recorded.

## Decision

When deps cannot tell, it keeps the finding or says the result is
incomplete. It never shows a gap as a clean scan.

### The not-compiled-in gate

- `Imported` gates only vulnerabilities. A `vuln` on a dependency that
  is not compiled in shows in the page's "Not compiled in" section. It
  never counts as active and never notifies. `store.Kind.Alerts` is the
  one rule.
- A `malicious` finding ignores the gate, because a malicious version's
  install scripts may already have run. Its banner says to check whether
  it was installed and rotate the credentials it could reach.
- Only Go computes reachability. Every other discoverer, mise rows
  included, sets `Imported` true.
- Go fails open. When `go list -deps` fails, prints output that does not
  parse, or finds no module, every dependency of that `go.mod` stays
  `Imported`.

### Doubt keeps the finding

- An OSV advisory found for a GitHub Action by name alone stays unless
  the version falls outside every `ECOSYSTEM` or `SEMVER` range for the
  package. A label that is not a full numeric version, a record that did
  not load, and a bound that cannot be compared all keep it.
- An OSV record that fails to load keeps its finding with the id alone.
- A registry lookup that gets no answer marks the dependency
  `registry_unknown`. It keeps the registry findings the stored inventory
  held for that version. A result the registry checker leaves out counts
  as no answer.
- A scan asks no registry, so it keeps each version's registry state. A
  check during a later outage still has those findings to keep.

### A gap is shown, never read as clean

- A discoverer that fails for one repo and ecosystem becomes a saved
  discovery error, and the walk goes on with the rest. An OSV list of
  GitHub Actions names that cannot be read becomes one for each repo
  with an Action.
- The API, the Model Context Protocol (MCP) tools, `deps check`, the web
  page, doctor and the scan-complete event show the discovery errors and
  the `registry_unknown` count beside the findings. The event goes to warn,
  and the doctor checks `discovery-clean` and `registry-answered` fail.
- `deps_list_flagged` on a store with no dependencies adds a
  `zero_result_hint`: nothing was checked.

## Consequences

- npm, PyPI, Swift and GitHub Actions packages always count as compiled
  in (`services/deps/why.md`), so each of their vulnerabilities alerts.
  When the Go analysis cannot run, graph-only Go modules alert too.
- Reachability resolves for the current GOOS and GOARCH only. A module
  imported only on another platform reads as not compiled in, and its
  vulnerabilities do not alert.
- During a registry outage a version shows its last registry findings,
  marked unknown, until the registry answers again.
- The rule covers doubt, not failure. An OSV failure fails the whole
  check, and any other finding that drops out of a scan reads as gone.
- What would make the decision worth revisiting was not recorded.
