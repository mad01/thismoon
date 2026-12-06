# ADR-0035: d-man restarts itself when its binary changes

**Date:** 2026-07-06
**Status:** Accepted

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
  overwrites it, the process exits with code 0.
- launchd KeepAlive starts the new build.

## Consequences

- A rebuild applies itself with no sudo and no restart command.
- Adding a restart stanza to the d-man recipe brings the sudo prompt
  back.
- The restart depends on launchd KeepAlive. A d-man started by hand
  exits on a rebuild and stays down.
- What would make the decision worth revisiting was not recorded.
