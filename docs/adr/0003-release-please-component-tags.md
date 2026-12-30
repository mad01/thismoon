# Per-component releases via release-please manifest mode

Components release independently on merge to main: release-please in manifest mode, component tags in the form `svc/vX.Y.Z` (path prefix, slash separator). Artifact builds are a plain CI matrix job over the release tags.

## Considered Options

goreleaser's monorepo support was rejected because it is a Pro (paid) feature. A hand-rolled matrix job over `go build` covers the three target platforms without the license cost.

## Amendment (2026-12-06)

Recorded from the code on 2026-12-06; the decision is from 2026-07-10
(#46). It replaced a fine-grained personal access token from #13.

release-please runs on a token the release workflow mints from a GitHub
App, not on the default `GITHUB_TOKEN`.

- The default token may not create pull requests unless a repo-wide
  Actions setting is turned on, which is too broad a grant for a public
  repo. Pull requests it opens also never start the `ci.yml` checks.
- The App mints a new token per run that expires within the hour, so
  there is no long-lived token to rotate. Its pull requests start
  `ci.yml`.
- The App holds Contents, Pull requests and Issues read-write on this
  repo only. Issues is for the release-please labels.

The alternatives were not recorded.

## Amendment (2026-12-28)

The Go module has a tag of its own beside the component tags: `vX.Y.Z` with
no prefix, the version other repos pin this module at. A workflow cuts it,
not release-please, and it gets no GitHub Release and no artifact. ADR-0065
has the rule and the reason.

## Amendment (2026-12-30)

The module tag ended when the shared packages moved to repos of their own.
The workflow is gone, and `v0.1.0` is the only module tag it cut. ADR-0065
is retired. The component tags are the only tags this repo cuts now.
