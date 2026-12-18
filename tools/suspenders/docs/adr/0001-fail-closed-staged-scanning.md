# Fail-closed staged scanning

**Status:** Accepted, amended 2026-12-06, 2026-12-09 and 2026-12-18

A staged file that cannot be read from the git index (`git show :<path>` fails) blocks the commit with an error — it is never skipped with a warning. The file the scanner fails to read is exactly the file that could carry a secret unchecked, so completeness wins over availability. The explicit, auditable override is `git commit --no-verify`; silent skipping would weaken the guarantee every installed hook relies on without anyone noticing.

## Amendment (2026-12-06)

Staged content is now read with `git cat-file --batch`, not `git show`. A staged object git cannot find fails the scan, and so does one that is not a blob, such as a gitlink (`kit/secretscan/staged.go`). For a gitlink, the 2026-12-09 amendment replaces this.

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

The guard and the staged scan include typechanges (`--diff-filter=ACMRT`). A symlink replaced by a file used to pass both unread. A typechange reads like an added file of its new type. A symlink's blob is its link text, never the file it points to. A gitlink fails the scan, as any staged gitlink does. The gitlink paragraph below replaces this.

The guard checks a text file that git diffs as binary. A `-diff` or `binary` attribute, or `diff.<driver>.binary`, makes git print "Binary files differ" for a text file. The guard used to skip such a file. It now reads each blob git shows as binary and judges it by content, as git does with no attribute. A NUL byte in the first 8000 bytes means binary, and a binary file stays unchecked. A text blob has its added lines checked, from `git diff --text` of the two blobs, or every line when there is no earlier text.

A text blob over 1 MiB (`maxFileBytes`) is skipped and surfaced, as the scan skips a large staged blob. Failing instead would block every commit of a large lockfile marked `-diff`. To judge a large blob, the guard reads it through and keeps only its first 8000 bytes.

`history scan` uses the same rule and the same 1 MiB cap (`internal/history/blobs.go`). It used to skip every file `git log -p` shows as binary. The walk now reads each such blob from one `git cat-file --batch` that runs for the whole walk. It judges a blob by its first 8000 bytes before it reads on, and holds one blob at a time, so memory does not grow with the history. Past 4 MiB of a blob it does not keep, it starts a new cat-file instead of reading the rest. A text blob is diffed against the earlier text blob with `git diff --text`, one process per changed file, so each line keeps its number. A text blob over 1 MiB is listed as skipped with its commit and path. A blob git cannot find fails the walk.

The guard checks the path of each file a commit adds, copies or renames. It uses the same names, safe references, allow phrases and `guard.file_patterns`. A blocked name in a file name used to pass. A modified or type-changed file keeps its path, so its path is not checked again. The finding names the path. `suspenders scan` without `--staged` checks the path of every tracked file the same way, also when it skips the file's content.

A staged gitlink now passes the staged scan (2026-12-09). This replaces the rule above that a gitlink fails it. A gitlink is a submodule pointer, mode 160000. It holds no content, only the commit id of another repository. That repository's content is not in this repo's object store, so there is nothing here to scan, and that repository has its own guard. Failing the scan blocked every commit that adds a submodule or bumps its pointer, and the only way past was to skip the hook, which is worse.

The scan decides by the mode in `git diff --cached --raw`, not by a failed read, so it never reads a gitlink (`kit/secretscan/staged.go`). A missing blob, or a file mode that names an object that is not a blob, still fails the scan. Each gitlink is a skip: the skip note names its path as a submodule pointer that was not scanned. Its path still meets the file-name rules. A gitlink replaced by a file is scanned as an added file.

`suspenders scan` without `--staged` names a submodule the same way (2026-12-09). `ScanDir` and the guard's `CheckDir` read each tracked file's mode from `git ls-files --stage`. A gitlink whose working-tree entry is not a file, such as the submodule's folder, is a skip named a submodule pointer; a file in its place is still read. `ScanDir` used to call the folder not a regular file. `CheckDir` read the folder as a file and failed, so with the guard on, `scan` failed in every repo with a submodule.

`CheckDir` checks a tracked symlink by its link text, as its one line, and never reads through the link (2026-12-09); it used to follow the link, so a link to a folder failed `scan`, a file outside the repo was checked as repo content, and a blocked name in the link text passed.

`history scan` checks the same paths in every commit, with the same names, safe references and allow phrases. Its finding is marked as a file path. `history clean` rewrites file content and messages, never a path. It does not collect a path finding as a replacement; it lists the finding and leaves the rename to the user.

The walk stops `git log` when a callback fails. It used to wait for git to exit, and git could block forever writing to a pipe that was no longer read.

`history scan` checks blocked names only in the files `guard.file_patterns` select, in their content and their path, as the guard does. It used to check every file, so it reported names the guard lets through, and `history clean` collected them as replacements. The patterns go to git as pathspecs here too: one `git log --name-only` over the walked commits lists the paths they select (`PathsMatching` in `internal/history/walk.go`). A pathspec git rejects fails the walk. The patterns do not limit the secret scan, and every commit message is still checked.

`history clean` takes a blob as binary by the same rule, a NUL byte in its first 8000 bytes, and does not replace strings in it (`isBinary` in `internal/history/blobs.go`, shared with the walk). It used to look at the first 512 bytes only. So it rewrote a blob whose first NUL lies between the two, a blob git and the scan treat as binary.

`git log -p` reads attributes from the work tree, not from each commit. A bare clone, or a checkout without the `.gitattributes`, shows a file marked `-diff` or `binary` as text. The walk reads such a file by content either way, so it finds the same lines with the same numbers. One gap closed: a new file read by content kept the CR of each CRLF line, which the patch reader drops. It now drops it too (`numberLines` in `internal/history/blobs.go`).

## Amendment (2026-12-18)

In a repo the user's `trusted_repos` does not list, the scan and the guard ignore the suppressions in its `.suspenders.yaml` (tools/suspenders/docs/adr/0003). They still compile them. An `allowlist` glob or a `paths` glob that does not compile fails the run there too, as in a trusted repo, so a broken file reads the same whatever its trust (`applyIgnoreConfig` in `kit/secretscan/scanner.go`).
