# Releasing

Components release independently, on merge to main, with no manual tagging.
[release-please](https://github.com/googleapis/release-please) in manifest
mode watches each path registered in `release-please-config.json`. It keeps
one release PR open for every component with releasable changes. When that PR
merges, it cuts a `name/vX.Y.Z` tag plus a GitHub Release for each of those
components. A CI matrix job then builds and signs the artifacts.

The Go module has a tag of its own, for the repos that import its shared
packages: see [The module tag](#the-module-tag).

## Version bumps

Versions come from conventional commits, scoped by path. A commit touching
`services/present/` counts toward present's next release and nobody else's:

- `fix:` bumps the patch version
- `feat:` bumps the minor version
- `feat!:` (or a `BREAKING CHANGE:` footer) bumps the major version
- `chore:`, `docs:`, `ci:` and friends don't trigger a release

Current versions live in `.release-please-manifest.json`; don't edit it by
hand, release-please owns it.

### Merge methods

Squash is the default: the PR title becomes the one commit release-please
reads. A PR whose commits bump different components by different types (a
`fix` in one component, a `feat` in another) lands with a rebase merge
instead. Squashed, it would be one commit touching every component, and each
would get the same bump. Merge commits are turned off.

## The release PR

1. A releasable commit merges to main.
2. release-please opens (or updates) the release PR, `chore: release main`.
   It holds a version bump in the manifest and a generated changelog for each
   affected component.
3. Merging that PR creates each component's tag (`present/v1.2.3`) and
   GitHub Release.
4. The `artifacts` job fans out over every path released in that run and
   uploads the tarballs.

The release PR merges itself: the `release-pr-automerge` job turns on
auto-merge, so the PR lands once its required checks pass. Turning auto-merge
off on the PR holds the release until the next push to main updates the PR
and turns it back on.

### How far back release-please looks

On every run release-please walks main backwards from the head, fetching each commit's file list to map it to a component, and stops once it has passed every component's last release tag or reaches `commit-search-depth` (set to 200 in `release-please-config.json`; the tool's default is 500). A component whose last tag is deeper than that gets only the commits inside the window, which is also what happens to it today past 500: nothing is lost unless an unreleased change sits beyond the window. The window exists because the walk is hundreds of GitHub API calls, each of which can time out, and a release run was failing on that alone. If a component you expect to release does not show up in the release PR, check that its last tag is within the window; `commit-batch-size` (default 10 commits per request) is the other knob the tool offers.

## Upgrade notes

A change that needs an action on a machine that already runs the tools adds
an upgrade note, `docs/upgrade-notes/<id>.yaml`, in the PR that made the
change. Its `since` items read `<component> unreleased` at that point, because
the version does not exist yet. `make notes-check` checks the form of every
note, and CI runs it. The PR does not edit [UPGRADING.md](UPGRADING.md): the
release step builds that page from the notes.

When a release run cuts tags, a job in `release.yml` writes each new version
into the notes that read `<component> unreleased`, so `present unreleased`
becomes `present 1.31.0`. It fills only notes the release commit held, the
commit the tags point at, so a note merged after the release waits for the
next one. It then rebuilds `UPGRADING.md`, also when no note was filled, so a
`main only` note reaches the page too. When a note or the page changed, it
lands them in a `docs:` PR that merges itself; otherwise it opens no PR. A
`docs:` commit triggers no release. Until that PR lands, the newest notes are
only in `docs/upgrade-notes/`.

The job runs `.github/scripts/notes-fill-pr.sh`. It treats an open PR on its
branch as its own only when the App's bot opened it from this repo, so a fork
PR with the same branch name never gets auto-merge. A re-run is safe: it
pushes only when the notes or the page differ from the open PR, and it still
turns auto-merge on for that PR. When main already holds the notes and the
page, it closes its open PR. The branch `docs/upgrade-notes-fill` belongs to
the job: an open PR from that branch that someone else opened fails the job
until it is closed.

To do the same by hand, open a `docs:` PR from a checkout on another branch. Run
`make notes-fill COMPONENT=<name> VERSION=<X.Y.Z>` for each released
component, then `make notes-generate`. Both targets run `ralph notes` at the
version the `Makefile` pins, so they need no ralph install.

A user who follows main with ralph 0.5.0 or later sees new notes as hints
after `ralph up` moves the thismoon source. `ralph notes show` lists them
again.

The GitHub Release notes are the changelog release-please generates from the
commits, and they do not link to the upgrade notes. The README and the
`Since:` lines carry that link instead.

## Artifacts

Each released component gets, on its GitHub Release:

- `<name>_vX.Y.Z_darwin_arm64.tar.gz`: the binary, built natively on a
  macOS arm64 runner with `-trimpath` and `CGO_ENABLED=0`, build metadata
  embedded via ldflags
- `<name>_vX.Y.Z_darwin_arm64.mcpb`: only for a component with a
  `server.json`. An MCP Bundle (MCPB), a zip of the same binary and a
  `manifest.json`, which is the file the MCP registry entry points at
- `checksums.txt`: sha256 sums for every tarball and bundle
- `checksums.txt.bundle`: a cosign keyless signature over `checksums.txt`,
  signed with the workflow's GitHub OIDC identity

### MCP registry

A component with a `server.json` beside its `Makefile` is listed in the
[MCP registry](https://registry.modelcontextprotocol.io) as
`io.github.mad01/<name>`. The committed file holds the name, the
description and the arguments that start the MCP server. Its version, bundle
URL and bundle hash are zeros: the release fills them in a copy and never
writes them back.

On a release of that component, the artifacts job:

1. Packs the bundle with `.github/scripts/mcpb-pack.sh`, which derives the
   bundle's `manifest.json` from `server.json`.
2. Uploads the bundle with the other assets, and again on a release of its
   own, tagged `mcpb-<name>-<X.Y.Z>`. The registry entry points at that
   second copy: the registry takes a bundle URL only when the tag holds no
   slash, and a component's tag is `<name>/vX.Y.Z`. That release is never
   marked latest. Its bundle is the same file as on the component's
   release, where `checksums.txt` covers it.
3. Publishes the filled copy with `mcp-publisher`, logged in through the
   job's GitHub OIDC token. The registry accepts that token for the
   `io.github.mad01` name space with no secret stored in the repo.

The registry refuses a second publish of a version with other content, so a
wrong description is fixed by the next release. Every component
whose CLI has an `mcp` subcommand is listed. A new one needs its `server.json`;
`bash .github/scripts/mcpb-pack-test.sh` checks the file and CI runs it.

Artifacts target darwin/arm64 only; the platform is macOS-focused and the
linux targets carried no users (`docs/adr/0007`).

present is the one exception, for its shared mode (`docs/adr/0018`): a
present release also builds `ghcr.io/mad01/present` for linux/amd64 and
linux/arm64 from `services/present/Dockerfile`, tags it `X.Y.Z` and
`latest`, and signs the manifest digest keyless. Every push to main that
touches present also publishes `main` and `sha-<short>` tags, so a cluster
tracking main can follow it. The image job runs on an ubuntu runner apart
from the macOS artifacts job, through the composite action in
`.github/actions/present-image`.

## Build metadata

The ldflags set four variables in the shared
`github.com/mad01/thismoon/buildinfo` package, the same four every local
`make build` injects through `buildinfo.mk`:

| Variable | Release build |
|---|---|
| `Version` | `vX.Y.Z-<short-sha>` (a local build sets the short sha alone) |
| `Commit` | the full sha the tag points at |
| `Tag` | the component tag, `<name>/vX.Y.Z` |
| `BuildTime` | UTC, RFC 3339 |

A released binary reports all four with `<name> version -o json`, and services
serve the same object from `GET /version`, so you can ask a downloaded or
deployed binary which release it came from. Plain `<name> version` stays the
bare version token that status and ralph parse.

## The module tag

Other repos import the shared packages under `kit/`, `buildinfo/` and
`webkit/`, and pin this module in their own `go.mod`. The version they pin is
the module tag: `vX.Y.Z` with no prefix. A component tag is no version of the
module, because Go reads `present/v1.31.0` as the version of a module in a
`present/` folder (`docs/adr/0065`).

The `module tag` workflow (`.github/workflows/module-tag.yml`) runs on every
push to main and cuts the next tag when one is due. release-please has no part
in it. Nothing else comes with the tag: there is no release PR, GitHub
Release, changelog or artifact for it.

- **When a tag is due.** A file another module compiles differs from the last
  module tag. Four kinds of file count: a file under `kit/` or `buildinfo/`
  that is no test and no markdown, a Go file of webkit, a file in webkit's
  `dist/`, and `go.mod`. A change to a component alone cuts no tag.
- **Which version.** The module is on v0. A `feat` commit or a breaking
  change (`!`, or a `BREAKING CHANGE:` footer) among the commits that touched
  those files moves the minor version. Anything else moves the patch version.
  The workflow never moves the major version.
- **The first tag.** `v0.1.0`, cut by a manual run of the workflow:
  `gh workflow run module-tag.yml`. Until then a push cuts nothing. After it,
  a manual run does what a push does.

To see what a push would cut, without cutting it:

```sh
git fetch --tags
.github/scripts/module-tag.sh origin/main
```

It prints the tag that is due, or nothing. The reason goes to stderr.
`bash .github/scripts/module-tag-test.sh` runs every rule in a scratch
repository, and CI runs it.

### In a repo that imports the module

`go get github.com/mad01/thismoon@latest` moves the pin to the newest module
tag, and Dependabot proposes a module tag as it does any other tagged
version. A pin on a commit (`v0.0.0-<time>-<commit>`) sorts below every tag,
so the first update moves it to a tag.

`@latest` means the newest module tag for `go install` too.
`go install github.com/mad01/thismoon/services/present/cmd/present@latest`
builds present as it was at that tag, which can be behind main. Use `@main`
for the newest commit.

### A bad module tag

A module tag is never moved or deleted. The tag ruleset refuses both, and the
Go module proxy and checksum database keep every version they have served. So
fix the code: the fix cuts the next tag. To warn off whoever still pins the
bad version, add a `retract` line to `go.mod` in the same PR:

```
retract v0.4.1 // kit/confdir fails on a relative path
```

The `go` command then leaves that version out of `@latest`, and prints the
comment to whoever pins it. A PR that only adds the line cuts a tag too,
because `go.mod` changed.

## Verifying a release

```sh
cosign verify-blob \
  --bundle checksums.txt.bundle \
  --certificate-identity-regexp '^https://github.com/mad01/thismoon/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt

shasum -a 256 -c checksums.txt
```

The first command proves this repo's release workflow produced
`checksums.txt`; the second proves your tarball matches it.

For the present image:

```sh
cosign verify \
  --certificate-identity-regexp '^https://github.com/mad01/thismoon/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  ghcr.io/mad01/present:X.Y.Z
```

The package on ghcr.io has to be made public once, by hand, after the
first push; until then anonymous pulls (a kind cluster, a colleague's
cluster) fail.

## Adding a new component

Register the component in the `packages` map of
`release-please-config.json`:

```json
"services/newthing": { "component": "newthing" }
```

CI fails the PR if a Makefile-bearing component is missing from the map, so
you can't forget. The first release uses `initial-version` (0.1.0).

## Maintainer setup

Two pieces of repo configuration the workflow depends on:

- **GitHub App token**: release-please authenticates with a token minted
  per run by a GitHub App (`actions/create-github-app-token`), not the
  default `GITHUB_TOKEN`. The default may not create PRs without a repo-wide
  Actions toggle (too broad a grant for a public repo), and PRs it opens
  never trigger `ci.yml` checks. The App token expires within the hour, so
  there is no long-lived secret to rotate. Symptom of a missing or misscoped
  App: release-please fails with "Error adding to tree" or silently opens no
  PR.

  Setup (reproduce if the App is ever lost):

  1. Create a GitHub App under the account that owns the repo
     (`https://github.com/settings/apps/new`). Uncheck Webhook → Active;
     set "Only on this account".
  2. Repository permissions: Contents read-write, Pull requests read-write,
     Issues read-write. Issues is required for release-please's labels; the
     other two for the branch and the release PR.
  3. Create the App, note its App ID, then Generate a private key
     (downloads a `.pem`).
  4. Install the App on this repo only (App → Install App).
  5. Add two secrets to the `release` environment under
     `Settings → Environments → release`: `RELEASE_APP_ID` (the App
     ID) and `RELEASE_APP_PRIVATE_KEY` (the full `.pem`, including the
     `BEGIN`/`END` lines). The environment runs from `main` only, so a
     workflow on another branch cannot read the key.

  The `release.yml` `create-github-app-token` step exchanges these for a
  short-lived installation token each run. The private key itself doesn't
  expire, but it can be regenerated from the App's settings without touching
  the workflow.
- **Auto-merge and merge methods**: the repo setting "Allow auto-merge" must
  stay on, or the `release-pr-automerge` job fails. Squash and rebase merges
  are allowed and merge commits are off, both in the repo settings and in the
  `main` ruleset.
- **Concurrency group `release`**: two merges to main racing release-please
  can double-process the release PR, so runs queue instead of overlapping
  (`cancel-in-progress: false`).
