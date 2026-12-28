# kit/secretscan

The secret scanner behind [suspenders](https://github.com/mad01/suspenders), which
imports this package at a pinned version: the built-in detection rules, entropy
gating, per-repo suppression, and redaction. It lives in kit so any component
that needs to catch a checked-in secret uses the same rules as the pre-commit
hook.

- `DefaultRules` (content rules) and `DefaultFileRules` (filename rules) are
  the built-in sets. `New(rules)` builds a `Scanner`; `NewWatchRule` compiles
  a user pattern into a `Rule`.
- `ScanDir` scans git-tracked files, `ScanStaged` reads content from the
  index, and `ScanFile`, `ScanLine` and `CheckFileName` scan one input.
  `ScanContent` scans bytes that have not reached disk, under the path they
  are bound for.
- A `Finding` keeps the unredacted match in `RawMatch`. Print `Match` or
  `Context`, or pass the text through `Redact`.
- Skipped files (too large, unreadable, a submodule pointer) go to
  `Scanner.OnSkip`, or stderr when it is nil. A line over the size cap fails
  the scan.
- `LoadIgnoreConfig` reads a repo's `.suspenders.yaml`, and the inline
  `suspenders:ignore` marker suppresses findings on its line. A watch
  pattern, allowlist glob, or `paths` glob in that file that does not
  compile fails every scan method with the file and the entry named, like a
  file that does not parse.
- `Scanner.IgnoreChecksOnly` applies only the entries of that file that add
  checks (its watch rules) and drops its suppressions, for a file whose
  author the caller does not trust. `IgnoreConfig.ChecksOnly` and
  `Suppresses` sort the fields the same way for other callers.
- git runs through `repofind.GitCommand`, with the scanned tree's own
  fsmonitor command and hooks turned off.

Adding or tuning a rule: `docs/working-on-it.md` in
[mad01/suspenders](https://github.com/mad01/suspenders). Run the rule tests with `go test ./kit/secretscan/`.
