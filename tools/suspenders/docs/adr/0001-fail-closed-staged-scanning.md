# Fail-closed staged scanning

**Status:** Accepted, amended 2026-12-06 and 2026-12-09

A staged file that cannot be read from the git index (`git show :<path>` fails) blocks the commit with an error — it is never skipped with a warning. The file the scanner fails to read is exactly the file that could carry a secret unchecked, so completeness wins over availability. The explicit, auditable override is `git commit --no-verify`; silent skipping would weaken the guarantee every installed hook relies on without anyone noticing.

## Amendment (2026-12-06)

Staged content is now read with `git cat-file --batch`, not `git show`. A staged object git cannot find fails the scan, and so does one that is not a blob, such as a gitlink (`kit/secretscan/staged.go`).

Some files are skipped by design, and a skip is surfaced, never silent. The reason the code gives: a green scan must not hide files the scanner never read.

- The scanner and the guard skip a file over 1 MiB (`maxFileBytes`) to bound work. `ScanDir` and the guard's `CheckDir` also skip a tracked file they cannot stat, and `ScanDir` skips a file that is not a regular file. File-name rules still run on a file the scanner skips.
- A skip goes to the `OnSkip` callback when one is set, and to a line on stderr when none is.
- `suspenders scan` and `hook run` collect the skips of both checks and print them as one note on stderr. `hook run` prints it on every return path, a blocked commit included.
- A file that passes those checks and then fails to read is an error, not a skip.
- A line over 8 MiB (`maxLineBytes`) fails the scan instead of being skipped.

The scanner side lives in `kit/secretscan/scanner.go`, the guard side in `internal/guard/guard.go`. The skip rule came in with the import commit 2673dee8 (2026-07-07). Recorded from the code on 2026-12-06; the decision is older. The alternatives were not recorded.

A guard check that returns an error is the same case. The pre-commit hook blocks the commit with that error and names `git commit --no-verify` as the override; it no longer prints a warning and lets the commit through. `history scan`, and `history clean` when it finds its replacements by scanning, stop with the error instead of walking history without the blocked names, so a clean never rewrites history while leaving those names in place. A repo's `.suspenders.yaml` that cannot be parsed is the same case: the guard config cannot be built without it, so these commands and `scan` stop with an error naming the file instead of guarding with the global lists alone, and `doctor` reports it as a failed check. A watch pattern, allowlist glob, or ignore glob that does not compile, in the global config or the per-repo file, is an error too, never a skipped entry. A skipped watch rule weakens the scan; a skipped allowance or ignore glob only makes it stricter, but would do nothing without anyone being told, so it fails the same way rather than warning.

## Amendment (2026-12-09)

A top-level `exclude` glob or a hook's `repos` glob that does not compile fails the config load (`internal/config/config.go`), so every command stops with the file and the entry named. The repo matcher used to skip such a glob, which guarded a repo the config opts out or stopped a hook from running, with no word to the user.

A hook's `file_patterns` entry that does not compile fails the load the same way. The file matcher used to skip it, so the hook never ran. The load and the matcher both use `path.Match`. The matcher used `filepath.Match` before. It stops at the first part of a pattern that fails to match, so a check with it misses an error later in the pattern, as in `*.go*[`.

A `guard.file_patterns` entry goes to git as a pathspec. git takes a glob it cannot use (an unclosed `[`, an unknown `[:class:]`, a trailing `\`) without an error and matches no file with it, so the guard skipped those files in silence. Such an entry now fails the load too (`internal/config/pathspec.go`). The check follows git's glob rules, not `path.Match`, which refuses brackets git accepts, such as `[]a]`. A pathspec git rejects, such as unknown magic, already fails the guard at run time, which blocks the commit.

A post-merge hook now honors `file_patterns`. It runs when a file the merge changed matches: git's `ORIG_HEAD..HEAD`, plus the staged files a squash merge leaves. It used to run on every merge, so the field did nothing there. When git cannot list the files, the hook runs, as a pre-commit hook does when git cannot list the staged files.

The guard and the history walk read git's own patch. The guard passes `--no-ext-diff`, `--no-textconv`, `--no-color` and `--submodule=short` to `git diff`. With them, an external diff, a textconv filter, `color.diff=always` or `diff.submodule=diff` in the user's or the repo's config cannot change the lines it checks; the first three used to hide every added line from it. `git log -p` in the walk runs textconv filters by default, so it takes `--no-textconv` and `--submodule=short` too, and pins the `a/` and `b/` prefixes its path parsing expects. The guard reads the diff with the scanner's 8 MiB line cap and fails on a longer line. It used to stop at the first line over 64 KiB and pass the rest of the diff unchecked.
