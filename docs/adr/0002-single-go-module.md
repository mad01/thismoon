# Single Go module for the whole repo

One `go.mod` at the root (`github.com/mad01/thismoon`, go 1.26.2); components are plain packages inside it. webkit becomes an in-module package, which kills the pseudo-version pin dance where every service repo had to bump its webkit dependency after each change (`update-webkit-all`). The trade-off: a breaking webkit change touches all its consumers in one PR. That is accepted, since the same person maintains both sides and atomic updates are the point.

**Amended 2026-12-19:** a tool can move to a repo of its own. It then imports the packages under `kit/` as a module (`github.com/mad01/thismoon`) at a pinned version, so a breaking `kit` change no longer reaches it in the same pull request; ADR-0011 keeps `kit` additive-only for that reason. humanizer is the first Go tool to do so, now in [mad01/humanizer](https://github.com/mad01/humanizer); belt, csl, suspenders, worklog and srtspec followed on 2026-12-28. A package under `kit/` can so have its only importer in another repo. Inside this repo the rule stands: one `go.mod`, no nested ones. The root `go.mod` now says go 1.27.5.

**Amended 2026-12-28:** the version a moved tool pins can be a module tag, `vX.Y.Z` with no prefix. ADR-0065 says when one is cut.
