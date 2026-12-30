# ADR-0010: guard tools read only their own config

**Date:** 2026-08-28
**Status:** Accepted, amended 2026-11-01, 2026-11-21, 2026-12-06 and 2026-12-18

**Scope:** `tools/belt`, `tools/suspenders`, and any future guard tool.
Decided after a code audit of every exemption mechanism in both tools.

## Context

belt and suspenders guard the same risk at different moments: belt denies an
agent's tool call before it runs, suspenders blocks a commit. Both derive a
blocked-name set from local checkouts via `moon-kit/repofind`, and their name
config sections share one shape.

Until this decision, belt also read two configs it does not own. When its
own `internal_names` section was absent, it loaded the `guard:` section of
the suspenders config as a fallback. When its own section was present, it
replaced that fallback wholesale. So a partial section (say, only
`allow_phrases`) silently blanked the rest of the name set, while
suspenders kept blocking at commit time.

The read was one-directional: suspenders never saw belt-only keys, so an
exemption written on the belt side did nothing at commit time. The shipped
example config even described the belt section as feeding the suspenders
guard, which it never did. The coupling promised a unification it could not
deliver: the two tools' name derivations had already drifted (case handling,
minimum length, wildcard expansion) while the shared-file story suggested
they agreed.

belt's second foreign read, the Claude settings deny lists, was
unconditional and undocumented as a config surface of its own.

## Decision

Guard tools are config-standalone. belt and suspenders each read exactly one
guard config: their own file. Neither file is a fallback for the other, in
either direction, and an absent belt `internal_names` section means an empty
name set, honest emptiness over a hidden read.

Reads of non-guard platform surfaces are the narrow exception, and every one
must be explicit: named in the tool's `Paths`, switchable where a switch
makes sense, and reported by `doctor`. belt has exactly one: the Claude
settings files (`permissions.deny` Bash entries for `script-deny-list`),
behind the `claude_settings.enabled` key. That key defaults to true so the
script guard keeps enforcing the shared deny list on machines that never
wrote it. Setting it false stops belt opening the Claude settings at all,
leaving the guard with `extra_patterns` only. Nothing else may be read: a
new foreign surface needs a new decision here.

Machine profiles are a provisioning concern, not a runtime one. belt used to
read the ralph machine config as a profiles fallback. It also branched on
the profile at hook time (a literal "personal" check bypassing
git-push-main, `profile` gates on rules, a profile-keyed allowlist only one
guard read). All of it was provision-time filtering executed at runtime: a
machine's class is written once when the machine is provisioned and never
changes between hook calls. So belt has no profile vocabulary at all: the
provisioning layer renders one belt config per machine class. A guard or
rule meant for only some machines is absent (or disabled) in the other
classes' rendered files. git-push-main's personal-machine bypass becomes
`enabled: false` in the personal rendering, which is what the profile check
always meant.

Agreement between the two name guards lives in shared code and shared shape,
not shared files: both call the same `moon-kit/repofind` derivation. The config
sections stay shape-compatible so the provisioning layer (the consuming
repo's recipes, ADR-0006) can render one authored block into both files.
Single-point authoring is a provision-time concern, not a read-time
one.

## Consequences

An exemption now has to be present in both tools' configs to cover both
moments. The divergence failure mode is a blocked commit, never a leak, and
templating both files from one block removes the double bookkeeping. A
machine that relied on the old fallback loses its belt name set until its
belt config carries `internal_names`; `belt doctor` states plainly that
the guard has nothing to match.

Dropping the profile vocabulary constrains rollout order: the YAML parser
ignores unknown keys. So a fleet-shared config still carrying `profile:`
gates would have those rules silently fire on every machine class under the
new belt. The per-class rendered configs must land in the consuming repo
before the fleet builds this belt. The wrong-file-on-wrong-machine failure
mode this introduces is mitigated the same way the rest of the config is
debugged. `belt config` prints the resolved file, and the rendering recipe
names which class it installed.

All of this is a breaking config change for belt, released as one major
bump. What stays open, tracked as follow-up to the same audit: moving the
derivation and matching semantics both tools duplicate into one shared
package so their behavior cannot drift apart again.

## Amendment, 2026-11-01

belt doctor also reads `hooks.PostToolUse` from the same Claude settings
files, to check that the entry running `belt hint read` has a matcher that
lets `mcp__csl__csl_read` through (thismoon #363). The read is doctor-only:
no guard or hint decision depends on it. It sits behind the same
`claude_settings.enabled` switch, in the files already named in `Paths`,
and doctor reports what it found. The surface stays the Claude
settings files; this names a second key in them. Any further key or file
still needs a new decision here.

## Amendment, 2026-11-21

The `permissions.deny` Bash entries now feed two guards. script-deny-list
applies them inside scripts, as before. direct-deny-list applies them to
the commands a call runs itself. The read is the same: the same key, in
the files already named in `Paths`, behind the same
`claude_settings.enabled` switch, and doctor reports it. With the switch
off, direct-deny-list has nothing to read, and doctor says so on its line.
`extra_patterns` still feeds script-deny-list only.

Both guards read an entry on argv, in Claude Code's wildcard form, not
only as text. So the flags before and between its verbs, a `*` group of
required options, and a phrase all count. Claude Code reads the same entry
as a text prefix, a narrower match. belt runs first, so its wider reading
decides. No new key or file is read.

## Amendment (2026-12-06)

A guard tool's own config file is either absent or usable. A missing file
means the built-in defaults, every guard armed and no rules, so a machine
that never wrote one still gets the guardrails. A file that is present but
does not parse or validate is an error every caller must surface. belt
denies every guarded tool call with `belt[config]`, naming the file to
fix; on the hint path, which has no denial, the same text travels as
advice. suspenders fails the hook run. A file the config lists under
`include` that is missing or broken is the same error (ADR-0016). belt
does not fall back from a broken YAML config to the legacy TOML file.

The reason the code gives: belt cannot tell an empty rule set from an
unreadable one, and guessing "no rules" would turn a typo into a silently
disarmed guard. Every guard's rules live in that file, so going on would
run write-internal-names with no names and the commit guards with no
rules. A wedged session with a clear reason beats one that quietly
stopped being guarded.

Some surfaces are exempt, each by its own record. `belt record` writes
its entries with the defaults (ADR-0024). The `ledger` and `watch` values
are resolved, never rejected (ADR-0024), and an unusable allow root is
dropped with a doctor warning (ADR-0032). A repo's `.belt.yaml` never
denies (ADR-0012).

belt has failed closed this way since commit e9384860 (2026-08-29).
`TestRunDeniesOnUnreadableConfig` in belt and
`TestRunHookRun_malformedConfigFails` in suspenders pin it. ADR-0012 and
ADR-0024 already state it as a given. The alternatives were not recorded.

A config-registered external, a custom guard or a custom hint, runs with
the user's full environment. The code's reason: externals are
user-configured, not agent-configured, and belt never writes its own
config. A custom guard answers with its exit code: 0 allows, 1 denies.
Any other exit, a timeout or a failure to start allows the call with a
warn event, so a broken external fails open, never closed. A slow one
allows because a user-configured check must never stall every tool call
(the 5-second timeout). A custom hint that exits non-zero, runs past its
budget, fails to start or prints nothing is silent and posts a warn
event. So a broken external costs a session nothing but the budget, and
the event keeps it visible in the events log instead of
indistinguishable from a hint with nothing to say.

So a broken config denies, and a broken custom guard allows. Why the two
differ was not recorded. The alternatives were not recorded. Custom
guards came in with #12 (2026-08-25) and custom hints with #172
(2026-10-01). ADR-0026 keeps custom hints, and ADR-0032 counts a custom
guard that failed open as an unclean pass; neither decides these rules.

## Amendment (2026-12-18)

belt also reads Claude Code's auto memory settings, so the agent-memory
hint can leave out a store Claude Code loads itself (thismoon #427, #453).
It reads three keys (`config.ResolveAutoMemory`):

- `autoMemoryDirectory`, a string: the directory Claude Code loads a
  `MEMORY.md` from. The highest source that sets it wins.
- `autoMemoryEnabled`, a bool: false in the highest source that sets it
  means auto memory is off.
- `permissions.blockReadsOutsideWorkingDirectories`, a bool: true in any
  source, with the directory from a project or local file, means Claude
  Code may load none of it.

It also reads the `CLAUDE_CODE_DISABLE_AUTO_MEMORY` environment variable,
which outranks `autoMemoryEnabled`: `1`, `true`, `yes` or `on` turns auto
memory off, and `0` overrides `autoMemoryEnabled`. The read block still
applies under `0`.

The keys come from the files Claude Code reads them from, lowest
precedence first (`config.ClaudeSources.For`):

1. user: `~/.claude/settings.json`.
2. project: `.claude/settings.json` in the session's directory.
3. local: `.claude/settings.local.json` in the session's directory, then
   the one at the main checkout root, which one `git rev-parse` finds. So
   `~/.claude/settings.local.json` is a source only for a session started
   in the home directory.
4. managed: `managed-settings.json` in
   `/Library/Application Support/ClaudeCode`, then each visible `*.json`
   file in its `managed-settings.d`, in name order.

Two readers use them. The agent-memory hint reads them only under
`belt hint session-start --agent claude-code`. belt doctor reads them for
its own working directory, and also reads the `hooks.SessionStart` entries
of `~/.claude/settings.json` and `~/.claude/settings.local.json`, to say
whether the entry that runs `belt hint session-start` passes the flag. No
guard decision depends on any of it.

The reads sit behind the same `claude_settings.enabled` switch: with it
off, belt opens none of these files. `Paths` names the two sources that do
not depend on the session's directory (`ClaudeUser`, `ClaudeManagedDir`).
The project and local files follow from that directory. A missing file
adds nothing. Each of these is an error: a file that exists but cannot be
read, a file that does not parse, a key of the wrong type, a
`managed-settings.d` that exists but cannot be listed, and a `git
rev-parse` that fails with any status but 128 (not a git repository), a
timeout or a missing git included. The hint then keeps every store, and
doctor prints one `cannot tell` line with the error. Otherwise doctor
names, for each store a setting points at, the scope and file it came
from.
