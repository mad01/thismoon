# Security updates

thismoon moves its dependencies in two ways. A security fix opens its own pull request as soon as an advisory is known. Every other new version of a Go module, a `webkit` npm package or a GitHub Action waits for a weekly pull request. Merging to main deploys to every machine, so a person merges each of these pull requests by hand.

## What watches the dependencies

- govulncheck (`.github/workflows/govulncheck.yml`) checks the Go standard library and every Go module against the Go vulnerability database, and reports only vulnerable code that thismoon calls. The workflow runs on pull requests that change `go.mod` or `go.sum`, every Monday, and on demand from the Actions tab. Because it isn't part of `ci-ok`, a new advisory turns the check red without blocking other merges.
- Dependabot security updates open a pull request when an advisory hits a Go module, an npm package in the `webkit` lockfile, or a GitHub Action. The two composite actions under `.github/actions` count too. `.github/dependabot.yml` sets the commit prefixes.
- Dependabot version updates run every Monday and open at most one grouped pull request each for Go modules, `webkit` npm packages and GitHub Actions. A new version is at least three days old before it is proposed.
- The deps service (`services/deps`) checks the pinned dependencies of every local repo against the Open Source Vulnerabilities (OSV) database. It reads `go.sum`, so it also flags modules the build never imports. For Go, govulncheck decides.

The base image of the build-only container (`webkit/Dockerfile.build`) has no watcher. It pulls the current image for its tag on each build. The `present` image pins its base images by digest, and the Go bump below moves its build image.

## Merge a weekly pull request

- A Go modules bump touches only the root `go.mod` and `go.sum`. The root belongs to no component, so the bump alone cuts no component release. A Mac that follows main still gets it: the next plain `ralph up` rebuilds every component (see [Get a merged bump onto a Mac](#get-a-merged-bump-onto-a-mac)). An install from a release gets it with the component's next release. If a new version needs a code change in a component, add it to the same pull request, and the `fix` prefix gives that component a patch release.
- In a `webkit` npm bump, a new `esbuild` or `prismjs` can change the committed bundle, and then the `webkit` CI job fails. Run `make -C webkit build` on the branch and commit `webkit/dist/`. The bump cuts no release.
- For a GitHub Actions bump, CI runs the new versions in `ci.yml`. `release.yml` runs only after the merge, so watch the next release.

## When govulncheck fails

Look at the module the finding names. For a Go module, run `go get <module>@<fixed version>` and `go mod tidy`, then `make test`, and open a pull request. For `stdlib`, the standard library, only a new Go release fixes it, so follow the Go bump below.

To reproduce a finding, run `go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...` at the repo root with the Go version from `go.mod`. Don't use a govulncheck binary built with an older Go: it fails to load the packages, while `go run` builds it with the current one.

## Bump the Go version

1. Run `go mod edit -go=<version>` at the repo root. CI reads its Go version from `go.mod`.
2. Move the golang base image. `services/present/Dockerfile` pins a digest: take the new one from `docker buildx imagetools inspect golang:<version>-bookworm`.
3. Update the docs that name the old version, found with `git grep -n '<old version>'`.
4. Move the consuming repo's Go pin to the same version, so code outside this repo builds on it too. thismoon builds switch to the version in `go.mod` through `GOTOOLCHAIN=auto` either way, so the two changes can merge in either order.

The bump needs no upgrade note, because a plain `ralph up` rebuilds every component on the new Go version.

## Get a merged bump onto a Mac

1. Run `ralph up`. It pulls main and rebuilds every component when main has a new commit, even one that changes only the root `go.mod`. Each component's recipe sets `version_check = true`, so ralph compares the commit the installed binary reports with the newest commit of the source, and rebuilds when they differ. It then restarts each service whose binary changed.
2. Start new agent sessions. A running session keeps its MCP servers on the old binaries.
3. Check a binary that uses the module, here `present` and `goldmark`:

   ```sh
   go version -m ~/code/bin/present | grep -E 'goldmark|vcs.revision'
   git -C ~/.config/ralph/sources/thismoon rev-parse HEAD
   ```

   The `dep` line shows the version the binary was built with, and `vcs.revision` matches the commit the second command prints. A binary with no `dep` line for a module doesn't contain it. For a Go bump, `go version ~/code/bin/present` prints the Go version.

`ralph up --reset-builds` is for a rebuild that no new commit asks for, such as after a change to the build tools on the Mac. It is also the way to rebuild a package whose recipe has no `version_check`: ralph then looks only at the package's own directory and misses a change to the root `go.mod`. The flag clears every build record, so ralph rebuilds the packages of all its sources and runs each `once` build again. It doesn't help when the recipe source is pinned to a tag or an older commit: move the pin first.
