# suspenders configuration

## Where config lives

- Global config: `~/.config/suspenders/config.yaml`, or `$XDG_CONFIG_HOME/suspenders/config.yaml` when that variable holds an absolute path. YAML format. `--config <path>` and `$SUSPENDERS_CONFIG` relocate the file; the flag wins over the variable, and a leading `~` expands.
- The config file is optional and **suspenders never creates it**. With no file, the defaults documented under Keys are what suspenders runs with, held in memory. Run `suspenders config init` to write a file with those defaults when you want one to edit; it refuses to overwrite an existing file. Loading used to write this file on first run. Under a git pre-commit hook that meant creating one wherever git had left the process, and persisting one machine's directory layout onto every other machine that ran the tool.
- A config file that exists but cannot be read or parsed is an error, never a silent fallback to the defaults. `hook run`, `scan`, `doctor`, and the `hook install/update/status` commands all fail on it, so a broken file blocks the commit instead of checking it against nothing. A names file listed under `guard.include` that is missing or does not parse is the same error. `suspenders config` is the exception: it reports the parse error in its header and prints the defaults anyway, so the reference stays readable while the file is broken.
- An unresolvable home directory (no `$HOME`, no `$XDG_CONFIG_HOME`) is also an error. The old behavior resolved `./.config/suspenders/config.yaml` relative to the working directory, which inside a pre-commit hook is the repository being committed to.
- Per-repo overrides: `.suspenders.yaml` (or `.suspenders.yml`) at a repository's root. Resolved from the scan root or the enclosing git top-level. `scan`, the pre-commit hook, `history scan`, and `history clean` read it. Its suppressions count only in a repo `trusted_repos` lists; see Keys.
- A per-repo file that exists but cannot be read or parsed is an error, never a fallback to the global lists, which would drop the names that repo guards. `hook run`, `scan`, `history scan`, and `history clean` stop on it, so the commit is blocked; `doctor` marks it BROKEN, derives no name list, and exits non-zero. A repo with no per-repo file is fine.
- An entry that does not compile is the same kind of error, in the global file and in `.suspenders.yaml` alike: a `watch` pattern that is not a valid regular expression, an `allowlist` path glob, or a per-repo `paths` glob. An untrusted repo's file is checked the same way, the entries it ignores included. `hook run`, `scan`, `history scan`, and `history clean` when it finds its replacements by scanning, stop with an error naming the file and the entry, never skip it. A `history clean` given explicit replacements builds no scanner and does not read these entries. A skipped watch rule would weaken the scan; a skipped allowance or ignore glob would do nothing without saying so. `doctor` does not check these entries; `suspenders scan --staged` shows the error.
- A top-level `exclude` or `trusted_repos` glob, a hook's `repos` glob, or a hook's `file_patterns` entry that does not compile fails the config load, so every command stops with an error naming the file and the entry. A skipped exclude glob would guard a repo the config opts out; a skipped `repos` glob or file pattern would stop that hook from running.
- A `guard.file_patterns` entry git cannot use as a glob fails the config load the same way: an unclosed `[`, an unknown `[:class:]`, or a trailing `\`. git takes such an entry without an error and matches no file with it, so the entry would do nothing, with no word to the user.
- Precedence: per-repo `allowlist`, `watch`, `guard.allowlist`, and `guard.blocked_words` entries are appended to the corresponding global lists. Per-repo `rules`, `paths`, and `patterns` are repo-only ignore mechanisms with no global equivalent. Nothing in the per-repo file replaces a global value outright. In a repo `trusted_repos` does not list, only `watch` and `guard.blocked_words` apply.
- `suspenders config` prints the config file path and the settings suspenders resolves to after defaults are applied, not just what the file spells out.

## Keys

- `dirs` (string list, default `["~/code/src", "~/workspace"]`): directories `hook install --all` and other `--all` commands walk to discover git repositories. A leading `~` expands to the home directory. The default applies when the key is absent; an explicit `dirs: []` means "discover nothing", and the `--all` commands then fail with `config sets no dirs` rather than walking the defaults or reporting success over zero repos.
- `exclude` (string list, default empty): repo name globs (`org/repo`) skipped by `--all` discovery and exempt from the guard when committing inside them. A matching repo's name still contributes to the blocked name list for other repos, deliberately.
- `trusted_repos` (string list, default empty): globs over `host/owner/repo` for the repos whose own `.suspenders.yaml` may drop findings, such as `github.com/<owner>/*` for every repo of one owner. The identity comes from the repo's origin remote, read by git from the config every linked worktree shares, and is matched without regard to case; `*` stops at `/`. In a repo no entry matches, or one with no origin remote, the file's `rules`, `paths`, `patterns`, `allowlist`, and `guard.allowlist` are ignored, with one line on stderr naming the file and the reason; its `watch` and `guard.blocked_words` still apply. Trust is by name: a copied tree can claim any remote in its own `.git/config`, so list only names whose file you write or review (tools/suspenders/docs/adr/0003).
- `watch` (list of rule objects, default empty): custom secret-detection rules layered on top of the built-in rules.
  - `id` (string): rule identifier.
  - `description` (string): shown in finding output.
  - `pattern` (string): regular expression to match.
  - `severity` (string): `high`, `medium`, or `low`.
- `allowlist` (list of entries, default empty): exact-match secret values known to be safe, suppressed globally regardless of which rule matched them.
  - `match` (string): the exact value to allow.
  - `description` (string, optional): why it's safe.
  - `paths` (string list, optional): restrict the allowance to files matching these globs; omitted means every path.

### Scan

- `scan.enabled` (bool, default `true`): toggles the built-in secret scanner. The field left out of the file resolves to enabled, kept for backwards compatibility; the guard and external hooks still run when this is `false`.
- `scan.exclude_rules` (string list, default empty): rule IDs removed globally, in every repo. This is rule exclusion, distinct from a per-repo rule ignore in `.suspenders.yaml`.

### Guard

The internal-reference guard blocks commits that mention internal org or repo names, or any additional blocked word, in a public repo.

At commit time it checks the lines a commit adds. It also checks the path of each file the commit adds, copies or renames. A modified or type-changed file keeps its path, so that path is not checked again. A text file that git shows as binary, because of a `-diff` or `binary` attribute or `diff.<driver>.binary`, is checked by content like any text file. A file is binary when its first 8000 bytes hold a NUL byte, and a binary file is not checked. Such a text file over 1 MiB is skipped and listed in the skip note, not read.

`suspenders scan` without `--staged` checks every tracked file in the working tree: its content, and its path. The path is checked even when the content is skipped as binary or over 1 MiB, and the same `guard.file_patterns`, safe references and allow phrases apply.

`history scan` checks every commit the same way. It checks the paths of the files a commit adds, copies, renames or changes the type of. It checks a text file that git shows as binary by content. It checks blocked names only in the files `guard.file_patterns` select, in their content and their path, and in every commit message. A finding in a path is marked `(file path)`. Such a text file over 1 MiB is listed on stderr as skipped, with its commit. `history clean` does not rewrite a file path. It lists each blocked name in a path and leaves the rename to you.

- `guard.enabled` (bool, default `false`): turns the guard on. Off by default because it needs `workspace_dirs` pointed at real checkouts to be useful.
- `guard.workspace_dirs` (string list, default empty): directories walked to discover repos. Every discovered repo's org name, repo name, and checkout directory basename become blocked names. Repos inside these directories are themselves guard-exempt.
- `guard.blocked_words` (string list, default empty): terms added to the blocked name list regardless of workspace discovery, such as a brand name or an internal domain. Literal, case-insensitive match; `*` matches a run of non-space characters (`*.example.net`).
- `guard.allowlist` (string list, default empty): safe references, names that must never be treated as blocked even though discovery or `blocked_words` would otherwise collect them (for example `grpc/grpc-go`). This is a separate list from the top-level `allowlist` above, which holds secret values, not names.
- `guard.allow_phrases` (string list, default empty): exact phrases, matched case-insensitively, blanked out of the checked content before name matching. A sanctioned compound that contains a blocked name (a private companion repo called `dotfiles-<name>`, say) passes, while the bare name anywhere else still blocks. Honored by every check: staged diff, working-tree scan, history scan and clean.
- `guard.include` (string list, default empty): paths of shared names files, `~` allowed. A names file holds exactly `blocked_words`, `allowlist`, and `allow_phrases`. Each listed file's lists are appended to the three lists above at load time, in include order, and per-repo overrides layer on top of the merged result. belt lists the same files under its `internal_names.include`, so both guards read one source (docs/adr/0016). A listed file that is missing, carries any other key, or does not parse fails the load like a broken config.
- `guard.file_patterns` (string list, default empty, meaning every file): git pathspecs restricting which files the guard inspects for blocked names, in their content and in their path. `scan`, `history scan`, and `history clean` when it collects its replacements apply them the same way. They do not limit the secret scan.

### History

Settings for `history clean`.

- `history.replace_table` (map of string to string, default empty): old-to-new string mappings used when rewriting history; entries are applied longest-key-first to avoid partial matches.
- `history.redact_files` (string list, default empty): path globs whose blob content is replaced wholesale with a redaction placeholder in every commit, while the path itself stays in the tree. Bare names match at any directory depth.

### Hooks

External hook scripts run as part of a hook run, before the built-in guard and scan.

- `hooks.pre_commit` (list of hook entries, default empty): run in config order during the pre-commit hook run; the first failure stops the chain.
- `hooks.post_merge` (list of hook entries, default empty): run in config order during the post-merge hook run.

Each hook entry:

- `name` (string, required): identifier shown in logs and error messages.
- `command` (string, required): shell command executed via `sh -c`.
- `file_patterns` (string list, default empty, meaning every file): only run the hook if a file's base name matches one of these globs. Pre-commit checks the staged files. Post-merge checks the files the merge changed, staged ones included for a squash merge. When git cannot list the files, the hook runs.
- `repos` (string list, default empty, meaning every repo): only run the hook in repos whose `org/repo` name matches one of these globs.
- `enabled` (bool, default `true`): omit to leave the hook enabled; set `false` to disable it without removing the entry.

### Per-repo overrides (`.suspenders.yaml`)

Layered over the global config at a repository's root. Ignore rules, paths, and patterns are repo-only; allowlist, watch, and guard entries are appended to the corresponding global lists. The keys that drop a finding or a name (`rules`, `paths`, `patterns`, `allowlist`, `guard.allowlist`) count only in a repo `trusted_repos` lists. `watch` and `guard.blocked_words` add checks and count everywhere.

- `rules` (string list, default empty): rule IDs to ignore in this repo; the rule still runs everywhere else.
- `paths` (string list, default empty): file path globs whose findings are ignored in this repo.
- `patterns` (string list, default empty): literal substrings that, when present in a finding's match or context, are ignored.
- `allowlist` (list of entries, default empty): same shape as the global `allowlist`, appended to it for this repo.
- `watch` (list of rule objects, default empty): same shape as the global `watch`, appended to it for this repo.
- `guard.allowlist` (string list, default empty): safe references appended to the global guard allowlist for this repo.
- `guard.blocked_words` (string list, default empty): additional blocked names for this repo, appended to the global list.

## Environment variables

- `SUSPENDERS_CONFIG`: path to the config file, replacing the default location. `--config` wins over it.
- `XDG_CONFIG_HOME`: base directory for the config file. When unset or relative, suspenders falls back to `~/.config`, so the config path is `$XDG_CONFIG_HOME/suspenders/config.yaml` or `~/.config/suspenders/config.yaml`.
- `EVENTS_BASE_URL`: base URL for the local events service that a blocked commit posts a best-effort event to (default `http://127.0.0.1:7430`). Never read for anything else; the guard and scan have no environment-variable overrides.

## Example

```yaml
dirs:
  - ~/code/src
  - ~/workspace

exclude:
  - "*/vendor/*"

trusted_repos:
  - github.com/<owner>/*

scan:
  enabled: true
  exclude_rules:
    - generic-high-entropy

guard:
  enabled: true
  workspace_dirs:
    - ~/workspace
  blocked_words:
    - examplecorp
    - "*.examplecorp.net"
  allowlist:
    - grpc/grpc-go
  allow_phrases:
    - dotfiles-examplecorp
  include:
    - ~/.config/internal-names/common.yaml
  file_patterns:
    - "*.go"
    - "*.md"
    - "*.yaml"

watch:
  - id: internal-api-token
    description: Internal API token
    pattern: 'INTERNAL_TOKEN\s*=\s*(.+)'
    severity: high

allowlist:
  - match: AKIA<the-rest-of-a-known-fixture-key>
    description: AWS example key from documentation (spell out the real
      literal here; a placeholder is shown so this doc passes the scanner)
  - match: sk_test_1234567890
    paths: ["**/Makefile"]

history:
  replace_table:
    old.internal.net: new.example.com
  redact_files:
    - id_rsa
    - "certs/*.p12"

hooks:
  pre_commit:
    - name: go-vet
      command: go vet ./...
      file_patterns: ["*.go"]
      repos: ["mad01/ralph"]
  post_merge:
    - name: csl-reindex
      command: |
        mkdir -p "${HOME}/.config/csl" &&
        printf '%s\n' "$(git rev-parse --show-toplevel)" >> "${HOME}/.config/csl/reindex.queue"
```

Per-repo `.suspenders.yaml`:

```yaml
rules:
  - jwt-token

paths:
  - "**/*_test.go"

patterns:
  - EXAMPLE

allowlist:
  - match: test-dummy-key

guard:
  allowlist:
    - monitoring
  blocked_words:
    - project-x
```
