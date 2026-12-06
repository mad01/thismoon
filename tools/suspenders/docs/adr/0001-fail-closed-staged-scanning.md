# Fail-closed staged scanning

**Status:** Accepted, amended 2026-12-06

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
