# ADR-0035: d-man restarts itself when its binary changes

**Date:** 2026-07-06
**Status:** Retired

**Retired 2026-12-19:** d-man left this repository for its own,
[mad01/d-man](https://github.com/mad01/d-man), and nothing here implements
this decision any more. The record lives on there as d-man ADR-0035.

**Scope:** `recipes/d-man/recipe.toml` and the binary watch in
`services/d-man/internal/cli/serve.go`. Recorded from the code on
2026-12-06; the decision is older.

## Context

d-man runs as a root launchd daemon: it binds port 80 and writes
`/etc/hosts`. Other services restart through a restart stanza in their
recipe. For d-man that restart is `t-man --daemon restart`, which asks
for sudo on every `ralph up` that rebuilt the binary.

The alternatives were not recorded.

## Decision

- The d-man recipe has no `[packages.d_man.service]` restart stanza.
- `d-man serve` watches its own installed binary. When `make install`
  overwrites it, serve stops through the same shutdown as a stop signal:
  the listeners close and in-flight requests get the shutdown timeout to
  finish. The process then exits with code 0.
- launchd KeepAlive starts the new build.

## Consequences

- A rebuild applies itself with no sudo and no restart command.
- A request running when the binary changes finishes instead of being
  cut. One still running at the shutdown timeout makes serve exit
  non-zero, which KeepAlive restarts the same way.
- Adding a restart stanza to the d-man recipe brings the sudo prompt
  back.
- The restart depends on launchd KeepAlive. A d-man started by hand
  exits on a rebuild and stays down.
- What would make the decision worth revisiting was not recorded.
