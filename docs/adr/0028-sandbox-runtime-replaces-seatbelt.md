# ADR-0028: sandbox-runtime replaces hand-written seatbelt profiles

**Date:** 2026-10-26
**Status:** Accepted, amended 2026-12-06 and 2026-12-28

**Scope:** every process the fleet confines: the t-man services whose
settings ship here, and the MCP servers and install steps a consuming repo
registers. Decided 2026-10-25. The record lived in a
consuming repo until now and moves here because the decision is the
fleet's. ADR-0027 builds on it, and the 2026-10-25 amendments to ADR-0006
say where each settings file lives.

## Context

Every sandboxed MCP server and install step ran under a hand-written
seatbelt profile through `sandbox-exec`, one `.sb` file per process. Each
started from `(allow default)` and subtracted, and each repeated the same
scaffolding: a `HOME` parameter, parent-path metadata allows, `/dev/null`,
DNS sockets.

Seatbelt cannot filter egress by hostname. Every profile that needed HTTPS
allowed outbound port 443 to any host. So the argument the sandboxes were
there for did not hold: a poisoned dependency could read whatever the
profile allowed and send it anywhere.

The watcher attributed denials by process name. It carried a list of names
to match, and every new sandboxed process meant another entry.

[anthropics/sandbox-runtime](https://github.com/anthropics/sandbox-runtime)
(srt) generates a default-deny seatbelt profile from a short JSON settings
file. It routes network traffic through local HTTP and Socket Secure
(SOCKS) proxies that allow only the listed hosts and deny direct
connections. It is the sandbox Claude Code uses for its own shell, so macOS
changes that break it get fixed upstream.

## Decision

srt replaces the hand-written profiles.

- **Installed through mise**, as `npm:@anthropic-ai/sandbox-runtime`,
  pinned to an exact version. It is a security boundary, so a bump is a
  deliberate edit that re-checks every settings file. The consuming repo
  declares the pin; `srt-run` finds the binary through the mise shims.
- **One settings file per process**, at `~/.config/srt/<label>.json`, the
  same on every machine. It holds the static policy only. A file that is
  the same everywhere ships beside the service's recipe here; one a
  consuming repo owns ships from there (ADR-0006). No sandbox may write
  `~/.config/srt`, so no confined process can rewrite its own policy, and
  the files can be symlinks into a checkout.
- **One launch path.** `recipes/speak/srt-run.sh`, linked to
  `~/code/bin/srt-run`, runs
  `srt --settings <path> -- env SRT_RUN=<label> <argv>`. The label is the
  settings file's name. A wrapper in front of it resolves secrets outside
  the sandbox, rebuilds the environment with an `env -i` allow-list, and
  runs `cd /` first.
  **Amended by PR #500 (2026-11-14):** the launcher is now
  `recipes/srtspec/srt-run.sh`. It moved from the speak recipe to the
  srtspec recipe, and the link target `~/code/bin/srt-run` is unchanged.
  **Amended 2026-12-28:** that recipe is now in
  [mad01/srtspec](https://github.com/mad01/srtspec). The link target is
  still the same.
- **Egress by hostname, with per-machine hosts chosen at launch.** The
  settings name the hosts every machine uses. A host that differs per
  machine (an LLM proxy, a GitHub Enterprise instance, a shared present)
  arrives from the wrapper as `SRT_RUN_ALLOW_DOMAINS`, which `srt-run`
  merges in before srt starts. No machine's hostname lands in a committed
  file.
- **`*` is never allowed.** srt rejects a bare `*` in a settings file, and
  `srt-run` refuses one in `SRT_RUN_ALLOW_DOMAINS`.
- **Reads: deny `~`, carve back what the process needs.** srt globs cannot
  express "prose and Go files only", so a process that reads source gets
  the code roots back, and nested denies keep secret-shaped files (`.env`,
  `*.pem`, `*.key`, `.git/config`) unreadable inside them. The most
  specific rule wins.
- **The watcher stays ours.** The srt CLI records no violations (upstream
  issue #582), so `sandbox-watch` keeps streaming the unified log. Each
  srt denial carries the base64 of the command, and the watcher decodes
  the `SRT_RUN` label from it. There is no process list to maintain.
- **A process srt cannot confine is left out, not forced.** The speak-tts
  runtime needs `iokit-open` for Metal, which srt has no key for, so it
  keeps a seatbelt profile under t-man's `--sandbox-profile`. Every deny
  rule in that profile is tagged `(with message "SRT_RUN=speak-tts")`, so
  the watcher attributes it the same way. csl-web (ssh pulls the proxies
  cannot carry), sandbox-watch (the monitor itself) and d-man (a root
  daemon) stay outside; their manifests say `sandbox: none` and why.

The first-party Go services run under it too: events, keeper-of-facts,
moondb, catalog-web and present serve first, then deps, status and
speak-web. Their risk is module dependencies rather than code they
execute; the gain is egress default-deny and writes confined to the
service's own directory.

**Amended by PR #332 (2026-10-28):** keeper-of-facts and catalog-web left
the repo with their recipes. Neither runs now.

## Consequences

- A compromised dependency reaches only the hosts its settings name.
  Readable files can leave only through those hosts.
- A process that reads source can read any file under the code roots that
  isn't secret-shaped, a token in a YAML config included. Accepted: egress
  is pinned, and the calling agent reads the same files.
- Go binaries need `enableWeakerNetworkIsolation` to reach trustd for TLS
  verification, which srt documents as a possible exfiltration channel.
  Manifests say `tls: true` for it.
- The egress policy lives in two places: the settings and the wrapper that
  names the per-machine hosts. A wrapper change is a policy change and
  gets the same review. The merged copy a running process got is in
  `~/.config/srt/merged/<label>.json`.
- Settings must never sit in a directory their own sandbox can write.
  srt's `denyWrite` protects a regular file but only the target of a
  symlink, so a writable directory would let a confined process swap the
  link and widen its next launch.
- Seatbelt checks a symlink's resolved path, so a link inside an allowed
  directory is readable only when its target is allowed too.
- srt hands the child `TMPDIR` from `CLAUDE_CODE_TMPDIR`, else
  `/tmp/claude`, which it never creates. `srt-run` sets and creates it,
  and every settings file lists the temp roots in `allowWrite`.
- Each sandboxed process costs one srt parent process beside it, under bun
  when one is installed and node otherwise.
- Settings are read at spawn time: after a change, restart the process. A
  missing srt or settings file stops the launch; nothing runs unconfined.
- Reverting means restoring the deleted `.sb` files from git and pointing
  the wrappers back at `sandbox-exec`.

## Amendment (2026-12-06)

Recorded from the wrapper scripts on 2026-12-06; the decision is older.
The Decision names three things the wrapper does and not why:

- **Secrets resolve outside the sandbox** because the sandbox cannot read
  the secrets file.
- **`env -i` with an allow-list** because srt does not filter the
  environment. Without it every secret exported in the shell reaches the
  confined process.
- **`cd /` first** because the MCP client spawns the wrapper from the
  session's working directory. Inside a folder the sandbox may not read,
  `getcwd()` fails with EPERM.

**A denied read is an error that names another way.** Recorded from the
humanizer code on 2026-12-06; the rule is older. The humanizer MCP server
runs under the read rule above, so a path outside its carve-backs fails
with a permission error. Its code keeps that failure loud and points the
caller at a surface that can do the job:

- A read the sandbox denies is an error, never an empty result. The
  packages under the MCP handlers wrap each file-system error with `%w`,
  so `errors.Is(err, fs.ErrPermission)` still holds at the handler.
  `goscan.Scan` fails when it cannot list the root directory, and skips an
  unreadable subdirectory. Until 2026-09-30 it skipped the root's error
  too, and a denied directory came back as zero files with no error.
- The handler turns a permission error into a JSON error with an `error`
  and a `hint` field, and keeps the original error wrapped. Any other
  error passes through unchanged. When another tool or command does the
  same job, a `use_instead` field names it: `humanizer_detect` with the
  text inline for `humanizer_detect_file`, and the `humanizer ste` command
  for the glossary walk of `humanizer_detect`. `humanizer_scan_go` has no
  such field, since Go extraction needs a real path. Its hint names
  `humanizer scan --go`.
- The CLI is the way around a denial because it runs without the sandbox:
  the sandbox applies only when the MCP host starts the server.
- Which roots are readable is the consuming repo's choice, set in its srt
  settings. No message lists a machine's roots: the hints for a file or a
  Go path refer to the `allowRead` roots in `~/.config/srt/humanizer.json`
  instead. A list of
  roots was taken out of the messages on 2026-07-12, because it was wrong
  on any other machine.

The structured redirect came in on 2026-08-25, after a session retried
`humanizer_detect_file` on seven sibling paths in one denied directory.
With the field, one failure redirects instead of starting a retry chain.
The alternatives were not recorded.
