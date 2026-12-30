# ADR-0065: The Go module gets a tag of its own, cut by a workflow and not by release-please

**Date:** 2026-12-28
**Status:** Retired

The shared packages left this repository for modules of their own,
[mad01/moon-kit](https://github.com/mad01/moon-kit) and
[mad01/moon-webkit](https://github.com/mad01/moon-webkit), and each repo cuts its own
versions. Nothing here is left for another repo to import, so the workflow and
its script are gone and no module tag is cut any more. The only one ever cut,
`v0.1.0`, stays, since a tag is for good. So `go install <package>@latest`
keeps building `v0.1.0`, and the docs still say `@main`.

**Scope:** `.github/workflows/module-tag.yml`, `.github/scripts/module-tag.sh`,
and the version other repos pin `github.com/mad01/thismoon` at. Extends
ADR-0002 and ADR-0003.

## Context

The tools that moved to repos of their own import `kit/`, `buildinfo/` and
`webkit/` from this module, at a version pinned in their own `go.mod`
(ADR-0002). The module had no version to pin. A component tag such as
`present/v1.31.0` is none: Go reads a tag with a prefix as the version of a
module in that subdirectory, and no `go.mod` is there. So every importer
pinned a commit, as a pseudo-version (`v0.0.0-<time>-<commit>`). Dependabot
proposes tagged versions only, so those repos got no update pull request for
this module.

Three ways to cut a tag in the form `vX.Y.Z` were on the table:

- **A root package (`.`) in release-please.** release-please gives the root
  package every commit, and `exclude-paths` takes folders away, never a file
  at the repo root. In the two months before this record, 23 `feat` and
  `fix` commits touched a root-level file (`README.md`, `llms.txt`,
  `release-please-config.json`) and no shared package. Each would have moved
  the module version. Its tag also comes with a GitHub Release and a `.`
  entry in the released paths, which the artifacts and upgrade notes jobs
  would have to skip. A config change also cannot be tried in a local
  checkout: release-please reads its config from a pushed branch, through
  the GitHub API.
- **A workflow of our own.** It can name the files that count, it leaves
  `release.yml` alone, and its rule is a script a test runs.
- **A tag by hand.** Nothing to build, and it is forgotten: the importers
  are back on commits.

## Decision

- The **module tag** is `vX.Y.Z` with no prefix. `module-tag.yml` cuts it on
  a push to main, and `module-tag.sh` holds the rule.
- A tag is due when a file another module compiles differs from the last
  module tag: `kit/` and `buildinfo/` without tests and markdown, webkit's
  Go files and the `dist/` it embeds, and `go.mod`. A change to a component
  alone cuts none.
- The module stays on v0. A `feat` commit or a breaking change moves the
  minor version, anything else the patch version, and the workflow never
  moves the major version. Go holds a v0 module to no compatibility promise.
  From v2 on, a breaking change would also change the import path in every
  importer.
- The first tag is `v0.1.0`, cut by a manual run of the workflow. It sorts
  above every pseudo-version in the form `v0.0.0-<time>-<commit>`.
- Nothing else comes with the tag: there is no GitHub Release, changelog or
  artifact for it. release-please and `release.yml` never see it.
- A module tag is never moved or deleted. The tag ruleset refuses both, and
  the Go module proxy and checksum database keep every version they have
  served. The next version fixes a bad one. A `retract` line in `go.mod`
  warns off whoever still pins the bad one.

## Consequences

- At the rate of the two months before this record, about six module tags a
  week.
- The version says when the shared packages last changed. It says nothing
  about a component: the tagged commit holds each component as main had it
  then.
- `go install <package>@latest` now picks the last module tag, not the
  newest commit, so it can build a component that is behind main. The docs
  say `@main`.
- An importer's update pull request has no release notes for this module.
  The commits between the two tags are the record.
- Worth another look when release-please can limit a package to named
  paths, or when the shared packages move to a module of their own.
