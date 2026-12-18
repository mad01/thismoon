# belt

Guard, hint and ledger hooks for Claude Code sessions. belt inspects tool calls and either denies the risky ones before they run or advises after them, always with a reason the agent can act on. It also records session lifecycle events to a timeline, and can wake an idle session when an item arrives for it.

Named for the layer it adds: suspenders holds up the git side (pre-commit secret scanning and internal-name guard). belt holds up the session side, before anything reaches git.

belt has four concepts, and the split is deliberate (see `docs/adr/0008`, `docs/adr/0024` and `docs/adr/0032`):

- **Guards** run as a PreToolUse hook and can deny. They are reserved for damage that is hard to undo.
- **Allows** run in the same PreToolUse hook, only after every guard passed with no denial and no warning, and can answer allow so a call runs without a permission prompt. They cannot deny, and each is off until the config turns it on.
- **Hints** only advise. Most run as a PostToolUse hook after the tool call whose result stands; the rest ride session lifecycle events instead (SessionStart, SubagentStart and SubagentStop). A hint that misfires costs a few lines of ignored text rather than a stalled session. The one on SubagentStop keeps a subagent running one more turn on purpose, at most once per command.
- **Ledger** entries only record. `belt record` posts one entry to the events service per lifecycle event it is wired to: subagents starting and stopping, tasks completing, permission denials, notifications, compaction, session end, and turns that died on an API error. It never prints anything, so it cannot steer the session.

On top of the ledger sits one opt-in helper, `belt watch`, which wakes an idle session when an item addressed to it lands on the events service.

The one-paragraph summaries below say what each guard and hint does; [docs/hooks.md](docs/hooks.md) covers how each one decides, why it exists, how it fails, and the `~/.claude/settings.json` entries that wire belt up.

## Guards

Eleven built-in guards run against tool calls before they execute:

- `git-push-main`: blocks `git push` to main/master unless the repo is on the shared `direct_main_repos` list or the guard's `allow_repos`. Machines where direct pushes are fine (personal machines, say) disable the guard in their rendered config.
- `git-discard`: blocks git commands that throw away uncommitted work (`git stash`, `reset --hard`, a path checkout, a worktree `restore`, `clean -f`) unless the tree is already clean or nothing would be lost. A checkout, restore, clean or hard reset passes when every file it drops is already committed in HEAD, its upstream or origin's default branch, such as the leftovers of a half-finished pull. The reason names the first file that would lose content and tells the agent to save the work first or let the user run it with `! <command>`, since belt cannot see the user's go-ahead. `allow_repos` exempts repos, and `mode: soft` warns instead.
- `git-identity`: blocks `git commit` when the repo's `git config user.email` doesn't match the email the config expects for that repo. Rules match by repo pattern (exact `host/owner/repo` or a trailing `/*` org wildcard), so the repo decides the identity whatever machine the commit happens on. Soft mode downgrades the block to a warn event.
- `commit-guard`: nudges personal-repo work out of work hours. Commits to configured repos inside a local-time window are warned about (soft, the default) or blocked (hard). `always_allow` exempts repos needed at any hour, and `belt override set <name> --reason "..."` switches a rule off for a timed window. That window is 10 minutes by default and `--for` sizes it. The required `--reason` is archived to the events service. `belt override extend` pushes the window forward, and it expires on its own so a forgotten override can't disarm a rule for days.
- `direct-deny-list`: applies the Bash deny list from the Claude settings to the commands a call runs itself, read past global flags, quoting and wrappers. Claude Code reads `Bash(kubectl delete:*)` as a text prefix, so `kubectl -n prod delete pod x` and `sudo kubectl delete pod x` slip past it; this guard denies both. The denial asks the agent to hand the command to the user, who can type `! <command>`. It reads the settings entries only, never `extra_patterns`, and `mode: soft` turns denials into warn events.
- `script-deny-list`: deep deny inspection, applies the Bash deny list from the Claude settings inside scripts. `bash cleanup.sh` looks harmless to the permission system even when the script runs `kubectl delete`. This guard reads executed and sourced script files, inline `-c`/`-e` strings, heredocs, and stdin redirects and pipes into interpreters. It also reads the commands behind `eval`/`xargs`/`find -exec`, and a file written and then run or made executable inside the same command. It denies when any of that contains a deny-listed command. A heredoc that `cat` or `tee` writes to a document file (`.md`, `.txt` and a few more) outside dot and system directories is text, not commands. A document file in a temp folder (`/tmp`, `/var/tmp`, `~/.tmp` or `~/code/tmp`) counts too, as long as nothing below the folder is a dot directory or a symlink. That holds only when no other step in the command can run, copy or chmod that file. So a markdown file whose prose or code block names `kubectl delete` passes. Inline scripts match as text, with one narrow exception. A Python heredoc that is the whole command and runs as `python3 -I` is read as code when it imports only json, re, pathlib, textwrap, datetime or collections and names no os, sys, exec or eval. So a script that only writes a file naming `rm -rf` passes. Piping a `curl`/`wget` download straight into an interpreter is denied outright, since nothing can read what would run. Extra patterns (like `rm -rf`, or `re:`-prefixed regexes) come from the belt config; `mode: soft` turns denials into warn events.
- `write-internal-names`: blocks file writes that would put internal org/repo names into a public-bound repo: one on the config's `public_repos` list, or any github.com repo when a rendering has no such list. Names come from the `internal_names` section of belt's own config, plus the shared names files that section lists under `include`; belt reads no other tool's config. Leaving the section unset means an empty name set, called out by `belt doctor`. The suspenders pre-commit guard derives its list the same way from its own config, so the two layers agree when their configs do.
- `large-read`: refuses a Read with no `offset` and no `limit` of a text file of 600 lines or more (`large_file_lines`) inside a repo csl indexes, before the tokens are spent. The refusal hands over the `csl_ask` call for that file, the same call the read-size hint names, and says how far ranged reads pass. Ranged reads of such a file pass until the agent's Reads of it would cover half its lines (`ranged_read_share`); the range that crosses that is refused with the same `csl_ask` call, while a range of at most 100 lines (`small_range_lines`) always passes. The count comes from the agent's own transcript, counts each line once, and leaves out Reads the guard refused and Reads before the last compaction. A file the reading agent already edited or wrote in the session passes too; belt learns that from the agent's own transcript, so a subagent reviewing the main thread's edits is refused like any reader. In a linked git worktree of a repo csl indexes it refuses too, and the `csl_ask` call names the worktree's root, so csl answers from the worktree's own files. `csl_ask` reads a file whole or skips it, so for a file past its default of 6000 lines the call sets `max_lines` to fit. A file past the ceiling of 20000 lines gets no call: the refusal says to read it in ranges. A file the call cannot answer from passes: one under `node_modules`, `vendor` or another generated or hidden directory, one the repo's `.cslignore` matches, a symlink, a file over 2 MiB, or one with a NUL byte. Images, PDFs, notebooks, files outside the index and anything it cannot read pass. It needs its own PreToolUse entry, matcher `Read`, running `belt hook read`.
- `publish-internal-names`: the same name set and the same `public_repos` test, checked on the way out to a public-bound remote instead of on the way into a file. On the `bash` event it covers `git push`, `git commit -m`, `git tag`, and branch creation. For a push that means the pushed ref names plus the messages of the commits the remote doesn't have yet. It also covers the gh subcommands that write (pr, issue, release, repo, gist, label, api), reading any `--body-file` the call names. On the `external-text` event it covers the gh MCP tools the consuming repo routes to it. It checks every string in the call except the owner/repo pair, so PR bodies, `head` branch names, labels, and `push_files` content all count. Deletions are allowed, `allow_repos` exempts a private companion repo, and `mode: soft` turns denials into warn events for rollout. Targets that are public by nature (a gist, the gists API endpoints, `gh repo create` without `--private` or `--internal`, and their MCP twins) are guarded even when no `public_repos` list exists.
- `rm-temp`: refuses a Bash call whose every `rm` deletes only paths inside `/tmp`, `/var/tmp`, `~/.tmp` or `~/code/tmp`, a folder `mktemp` made earlier in the same command included, and hands over `toss-bin --temp-only` with those paths filled in. toss-bin needs no permission prompt and moves the paths to the trash, so the agent skips the dialog a settings ask rule on `rm` would show. Paths are judged as written, never on disk: `/tmp/../etc`, `/tmp` itself, relative paths and globs that could leave the folder are not temp. An rm with any target the guard cannot place inside a temp folder is left to the ask rule, and so is every rm when `toss-bin` is not on PATH.
- `file-discard`: blocks an `rm`, `unlink` or `shred` that may delete work no commit holds, and the same through `find -delete` or `-exec`, `rsync --delete`, `xargs`, GNU `parallel` and `$(...)`, a shell fed text it cannot read that names a delete, a `sed -i` or `perl -i` with no backup over files a glob, a feeder or `find -exec` hands it (a file named as plain text passes), a recursive delete in a Python, Node, Ruby or Perl script, and the body of a make target, an npm, yarn or pnpm script or a just recipe the command runs. A delete passes when every path it drops is inside a temp or cache folder, missing or empty, ignored by git, or the same as the version in HEAD, its upstream or origin's default branch. A delete of the home directory or the root is the user's alone, and so is anything outside a git work tree. In a script or build file git holds committed, a delete whose path belt cannot read passes, unless the same command changes that file first. The reason names the first loss and offers `toss-bin --safe-mode -r` with the same targets. `mode: soft` warns instead.
- `main-checkout`: keeps a repo's main checkout read-only. An Edit or Write of a file in a main checkout, and a git command that changes one (commit, checkout or switch to another branch, reset, merge, rebase, stash and the like), get the `git worktree add` command for a linked worktree, with `worktree_root` (default `~/.worktrees`) as its parent. `worktree_commands` hands over another tool's command instead for the checkouts under a path, where that tool makes the worktrees. Read-only git, `worktree add` and a fast-forward pull of the default branch still run there, so sync keeps working, and a linked worktree is never judged. `mode: hint`, the default, lets the call through and gives the reason as advice beside the result; `mode: deny` refuses it. `allow_repos` and `exclude_paths` exempt the stores whose workflow is direct work on the default branch.

Beyond the built-ins, a `custom_guards` config section registers named guards that shell out to an external command. The tool-call fields arrive as JSON on stdin. Exit 0 allows, and exit 1 denies with stdout as the reason. Anything else (a crash, a missing binary, a 5-second timeout) allows with a warn event, so a broken external never blocks work.

## Allows

One allow exists, and it is off until `allows.git-c-read.enabled` is set:

- `git-c-read`: answers allow for a Bash call made only of read-only `git -C <dir> <subcommand>` commands. A Claude Code rule like `Bash(git status:*)` never matches the `-C` form, and a wider rule would also match `git -C x -c core.fsmonitor=<cmd> status`, which runs code. The subcommand must be status, log, diff, show, rev-parse or ls-files, or the listing form of branch, remote or worktree, with no argument that writes a file, runs a program or reads outside the repo. The call may join such commands with `;`, `&&` or `||` and quote their arguments, and nothing else: a pipe, a redirect, a variable or a glob means no answer. The repo git would find from the dir must be a normal one, with no embedded git directory on the way up and no config that moves its work tree, and its work tree and git directory must both sit inside the session's own work tree or a directory listed under `allows.git-c-read.roots`. A linked worktree therefore needs its main checkout under a root too. A repository nested in another one's work tree there, such as an unpacked archive with a `.git` directory of its own, gets no answer, so under the session's work tree only the session's own repository and its linked worktrees count. Those roots are the safety boundary, because the read commands still run code a repo's own `.git/config` names, such as `core.fsmonitor`.

An allow has no denial path. When it gives no answer, the call goes to Claude Code's own permission check as before. Per the Claude Code hooks documentation, a hook allow skips the permission prompt and does not override a settings deny or ask rule. Whether it also skips the auto-mode classifier is not verified (docs/adr/0032).

## Hints

The built-in hints add advisory context the agent reads next to a tool result or at session boundaries:

- `prefer-csl`: after a bash command sweeps multiple files inside a repo csl already indexes, hands back the equivalent `csl search` command, then the `csl_search` call, with the pattern translated to zoekt syntax. It names the repo the command searched, following a leading `cd`, `git -C` or an absolute path. Inside a linked git worktree it hands over `--worktree <root>` instead, which searches the worktree's own index rather than the main checkout. It speaks once per checkout per agent per session. Pipe filters (`cmd | grep x`) and greps of one or two named files don't fire, since they aren't what csl replaces.
- `read-size`: fires after a Read or a `csl_read` without a range pulls in a file of 600 lines or more (`large_file_lines`, shared with the large-read guard) from a repo csl indexes. With large-read wired, a whole-file Read it refuses never runs, so the hint speaks for the reads the guard let through and for `csl_read`. It names the file and its line count, then hands over a `csl_ask` call scoped to that file, for when only an answer is needed. That is the guard's call, with the same `max_lines` rule, and past 20000 lines it points at ranged reads instead. After it come the `csl_outline` call for orientation, and `csl_read` or a ranged Read for a region the agent will edit. In a linked worktree of an indexed repo both calls name the worktree's root. After a Read it stays silent on a file the guard passes as one the call cannot answer from. It speaks only for file types `csl_outline` has symbols for, and once per file per agent per session, whichever of the two tools read it. Its PostToolUse matcher is `Read|mcp__csl__csl_read`, where the middle segment is the name the consuming repo registers the csl MCP server under.
- `commit-policy`: after a `git commit` lands on main or master of a repo not opted out via `exclude_repos`, states the branch + PR commit policy. It also hands back the two commands that move the commit onto a branch. The post-commit half of the branch-discipline pair: the git-push-main guard denies the push, this hint catches the mistake while it is still a cheap fix. Repos with no origin remote stay silent. A repo can version its own policy in a root `.belt.yaml` overlay (opt-out, replacement protected branches, an appended message); hints-only by design, guards never read repo files (docs/adr/0012).
- `lint-policy`: after a `git commit` in a repo whose root `.belt.yaml` declares a `hints.lint-policy.message`, relays that message once per session per repo. The repo states its own fmt/lint toolchain, belt only picks the moment (no language→tool table, nothing executed). A trigger that already names the toolchain (`make lint && git commit`) is skipped without spending the nudge.
- `moondb-inflight`: when a session opens inside a git checkout, lists the files other sessions edited there that no commit has taken yet. A commit, stash or reset then won't sweep up or throw away their work unseen. It asks moondb, keeps the files git status shows dirty, and caps at ten; outside a repo, or with moondb down or too old, it stays silent.
- `agent-memory`: when a session opens, injects the agent memory indexes (`~/.config/agent-memory/MEMORY.md`, plus `~/.config/agent-memory-work/MEMORY.md` on machines that have one). Cross-agent facts then arrive as context instead of relying on instruction prose to prompt a read. A missing store is silence, so the work index never appears on personal machines. The whole block stays within a 9,000-byte budget, under Claude Code's 10,000-character hook output limit; other session-start hints share that limit, so large ones can still push the combined output past it. The work index, when one exists, holds a quarter of it. `belt doctor` warns as the stores near the budget and names a store that gets cut. Claude Code's settings entry runs `belt hint session-start --agent claude-code`. With that flag, a store whose directory Claude Code's `autoMemoryDirectory` setting names is left out while auto memory is on, because Claude Code loads that `MEMORY.md` itself. belt reads the setting from the files Claude Code reads it from, with the same precedence; `~/.claude/settings.local.json` counts only for a session started in the home directory. The other store then gets the whole budget. Without the flag, as in Codex and pi, both stores are injected. `belt doctor` says which store a setting names, which file it came from, and whether the flag leaves it out or auto memory is off.
- `humanizer-check`: once per session, after a tool call publishes text to a system other people read, points at `humanizer_detect` while the wording can still be edited. A session that already ran a humanizer tool is left alone, and `exclude_tools` skips the tools another check already scans.
- `em-dash`: after a gh command or MCP call publishes text containing em dashes, says how many went out and asks for an edit replacing them. The user reads them as an AI tell, and `humanizer_detect` does not flag them. Fires on every offending publish.
- `subagent-silent`: when a subagent ends its turn while a background command it started is still running, keeps it running one more turn and asks it to wait for the command in the foreground and send its report last. Nothing wakes a subagent when the command ends after its turn, so "I'll report once it finishes" never arrives and the parent waits. It reads the subagent's own transcript for a background start with no completion notice or stop after it, not the wording of the final message. It is silent once a stop hook has already kept the subagent running, names each command once, and stays silent on any transcript it cannot read. Its SubagentStop entry runs `belt hint subagent-stop`.

Beyond the built-ins, a `custom_hints` config section registers named hints that shell out to an external command when a session starts (`session-start`) or when a subagent starts (`subagent-start`). A subagent-start hint's advice lands in the subagent's own context before its first prompt. The hook payload fields arrive as JSON on stdin, with the agent's id and type added inside a subagent, and the command's stdout becomes the advice under the usual `belt[<name>]:` prefix. A non-zero exit, a run past the budget (400 ms unless `timeout_ms` says otherwise), or empty stdout means silence plus a warn event. A broken external never breaks a session. An `agent_types` list limits a subagent-start hint to the subagent types it names, and any other spawn skips the command without a warning. This is the escape hatch for context that belongs to one machine, such as a private daily journal or a brief for worker subagents. The hint lives in that machine's rendered config rather than in a second hook or a compiled-in hint.

## Ledger and watcher

`belt record <event>` is the ledger entrypoint. It runs on ten Claude Code lifecycle hooks: SubagentStart, SubagentStop, TaskCompleted, TeammateIdle, PermissionDenied, Notification, PreCompact, PostCompact, SessionEnd and StopFailure. Each run posts one entry to the events service under the `belt-ledger` source. An entry is tagged with the session and agent ids, the entrypoint the agent was started from (`CLAUDE_CODE_ENTRYPOINT`), the working directory, and the repo, linked worktree, main checkout and branch the event happened in. A session-end entry carries no key, so a resumed session's second end is stored like the first; a consumer that wants one run per session keys its own events by the `session_id` tag. A headless run (`claude -p`, the SDK) ends under its own kind, `belt-ledger.headless-end`, so a workflow on `belt-ledger.session-end` never starts for it. A subagent-start entry also gets the model and effort its agent type declares, when `ledger.agent_types` in the config lists that type. A session and the subagents it spawns then leave one timeline that can be filtered per subagent or per worktree. A subagent's final message, a denial reason or a notification's text becomes the entry message, capped at 500 bytes.

StopFailure fires when a turn ends because the API gave up after its retries (rate limit, overload, auth, billing). Only the final error reaches the transcript, so without this entry a dead turn leaves no trace. The entry's title and its `error` tag name the error type, and the rendered API error is its message. Unlike the other events it isn't recorded at `info`: it is `warn` when the API gave up on a transient error and `error` when the user has to act.

`belt record` never writes to stdout or stderr and always exits 0 for a valid event, a broken config and a panic included. On SubagentStop any output keeps the subagent running, and on TaskCompleted, TeammateIdle and PreCompact a non-zero exit blocks. So the ledger is built to be unable to steer a session (docs/adr/0024).

`belt watch` is the opt-in inbox watcher, off until `watch.enabled` is set. It runs as an asyncRewake hook on Stop and SessionStart, so it starts each time the session goes idle. It polls the events service for entries under `belt-inbox` whose `to` tag is the session's id. When items arrive it prints them on stderr and exits 2, which wakes the session with them. It is the one belt command that exits non-zero on purpose. Each item is delivered once, and a watcher that times out, finds the service down, or is superseded by a newer one for the same session exits 0 silently.

## Install

Built and installed by ralph (`recipes/belt/recipe.toml`); hook registration lives in the consuming repo's Claude settings template, which agent-sync applies. A worked hooks block, the shape the maintainer's fleet installs, is in `examples/dotfiles/recipes/agent-config/settings.json` at the repo root, and a worked belt config file in `examples/dotfiles/recipes/claude-hooks/`. To build and install manually:

```bash
make build    # produces ./belt binary
make install  # build + cp to ~/code/bin/belt + adhoc codesign
```

## pi package

`pi/` brings the same guards and hints to the pi coding agent as a pi package. pi loads it in place, so a machine declares it in pi's `settings.json` as `{ "source": "~/.config/ralph/sources/thismoon/tools/belt/pi" }` and gets every merge to main on the next `ralph up`. It has three extensions:

- `permission-gate.ts` runs `belt check bash`, `belt check write` and `belt check external-text` before each tool call and blocks on a `DENY` line. It fails closed when belt is missing or errors. After belt it applies the allow, ask and deny lists from `~/.claude/settings.json`. Each belt denial is also announced on pi's extension bus as `belt:deny` with `{ kind, target, reason }`, which the session-band mod counts. Every denial someone decided (a belt guard, a Claude settings deny rule, or the user) is announced as `belt:permission-denied` with `{ source, reason, toolName, toolCallId }`, which `belt-hooks.ts` records in the ledger. pi-mcp-adapter's script mode (`mcpScript`) makes its MCP calls inside the adapter, where neither belt nor those lists see them, so every `mcpScript` call asks first. With no UI and no parent session to ask, that is a block. While it is loaded it sets `globalThis[Symbol.for("mad01.pi.belt-gate")]`. pi says nothing when a declared package path is missing, so an extension outside the package can check that marker and block tool calls when no gate loaded.
- `permission-broker.ts` carries a headless subagent's confirmation to the root session over a private socket, so a subagent never approves its own call.
- `belt-hooks.ts` runs `belt hint` at session start and after bash, read and publishing calls, and appends the advice. The read hint covers pi's `read` tool and csl's `csl_read`. The extension also records the session's lifecycle with `belt record`, in the background. It never blocks, and without belt it stays silent.

The gate does not run the read guard (large-read). Its edit exemption reads Claude Code's transcript format, and pi's session file is not one, so in pi the guard would refuse files pi had just edited. The read-size hint still speaks after a whole-file read there.

The ledger records map from pi events as below. Every payload carries `session_id` (pi's session id), `cwd` and `transcript_path` (the session file). It carries no `agent_type`, since Claude Code sets that only inside a subagent.

| pi event | `belt record` | Fields beside the session ones |
|----------|---------------|--------------------------------|
| `session_before_compact` | `pre-compact` | `trigger`: `manual`, or `auto` for pi's threshold and overflow compactions |
| `session_compact` | `post-compact` | `trigger`, as above |
| `session_shutdown`, except on a reload | `session-end` | `reason`: pi's `quit`, `new`, `resume` or `fork` |
| `belt:permission-denied` from the gate | `permission-denied` | `tool_name` (the MCP tool an MCP call resolves to), `tool_use_id`, `reason`: who denied it (`belt guard`, `settings deny rule` or `user`), a colon, then the gate's reason |
| `agent_settled` after a run whose last assistant message stopped on an error | `stop-failure` | `last_assistant_message`: pi's error text; `error`: its type (below) |

A failed compaction records nothing, so a `pre-compact` entry with no `post-compact` after it marks one. A user denial covers a rejected prompt, a saved always-deny rule, and a broker answer from the root session. A block nobody decided, such as a headless call with no broker, records nothing.

pi names no error type, so `belt-hooks.ts` reads one from the error text, and only on a clear signal. A 429 status is `rate_limit` and a 529 is `overloaded`. Failing a status, rate-limit wording is `rate_limit` and "overloaded" is `overloaded`. Any other 5xx is `server_error`. A status counts only where pi's providers put one: at the start, as `provider (503):`, or after `status code` or `HTTP`. Quota, billing and usage-limit wording makes the type `unknown`, since a 429 for an account limit is the user's to fix. Everything else is `unknown` too, a prompt that is too long included, because the ledger's types have no context-overflow value.

Hints skip a call that a codemode script made (one with a `parentToolCallId`). Its result goes back to the script, so the advice would go unread. `subagent-start`, `subagent-stop`, `task-completed`, `teammate-idle` and `notification` have no pi event, so the package records none of them.

Settings live in `~/.pi/agent/belt.json` (`PI_CODING_AGENT_DIR` moves the directory). Every key is optional and adds to or overrides the defaults, which name no machine-specific server. The server lists only grow, but an `mcpPrefixes` entry for a default prefix such as `csl_` remaps it. Unknown keys are ignored, and pi names them at session start and in `/permissions`:

| Key | Default | Effect |
|-----|---------|--------|
| `mcpPrefixes` | `csl_`, `humanizer_`, `worklog_` | Maps a direct adapter tool name such as `csl_search` back to its MCP server. |
| `externalTextGuardServers` | `gh_com` | MCP servers whose calls run `belt check external-text`: `mcp__<server>__<tool>` names, the `mcp` proxy with or without `server`, and the `mcp__<server>` namespace proxy. A tool name with the adapter's display or legacy prefix for one of these servers (`gh_com_create_gist`, `gh_5f_com_create_gist`), or with an `mcpPrefixes` prefix mapped to one, counts for it. A proxy call that names no server and carries no such prefix runs the check too, since the adapter may route it to one of these. A direct tool the adapter exposes with `toolPrefix: "none"` (a bare `create_gist`) carries no server in its name. The gate can't place it without reading the adapter's config, so it skips the check. |
| `externalTextHintServers` | `gh_com`, `linear` | MCP servers whose results run `belt hint external-text`. |
| `sandboxActiveEnv` | none | Env var a sandbox extension sets to `1`. While it is set, an unknown shell command runs without a prompt. |
| `sandboxAllowUnsandboxedEnv` | none | Env var a sandbox extension sets to `0` to switch unsandboxed retries off. Such a request is then blocked. |

A missing file means the defaults. A file that is present but unreadable blocks every tool call except reads until it is fixed, for the same reason a broken belt config denies. A symlink to a missing file counts as unreadable. `make test` runs the package tests after the Go tests; `make test-js` runs only them.

## Usage

Manual dry-runs, useful for checking what a guard would decide without going through a real Claude Code session:

```bash
belt check bash "git push origin main"
belt check bash "bash cleanup.sh"
belt check write --file README.md --content "mentions something internal"
belt check read --file "$PWD/docs/hooks.md" --transcript /dev/null
belt doctor
belt config
belt version
belt version -o json
```

`belt doctor` prints the resolved state behind those decisions. First comes the installed build (version, commit, release tag, build time) and which config file loaded, or failed to parse. Next are the guards, allows and hints in effect, with their allow/exclude counts and each enabled allow's roots. Doctor also probes moondb serve, which backs the moondb-inflight hint. The hint renders "moondb down" and "moondb too old" identically, as silence, so doctor is what tells them apart.

Doctor then shows the ledger and watch settings and whether the events service they post to and poll answers. An enabled watcher that cannot work is a warning. The last block is the full blocked-name set the write-internal-names and publish-internal-names guards match against. Doctor closes with a warnings section and exits 1 when that section is not empty, on a machine with no config at all included.

`belt config` prints the config file locations and every setting in effect after defaults are applied. That covers the guard and hint toggles, the resolved internal_names, and the Claude-settings Bash deny patterns the script guard enforces. `belt config --help` carries the annotated reference of every setting, including how `allow_repos` exempts a repo from a guard and `exclude_paths` exempts paths.

When a deny surprises you: `check` shows the verdict, `doctor` shows the state that produced it, `config` shows which file and key to change.

`belt version` prints the bare version token of the installed build. With `-o json` it prints the full build metadata (`version`, `commit`, `tag`, `build_time`), the same four keys every tool in this repo reports, so one probe can ask any of them what build is running.

`belt hook <event>`, `belt hint <event>`, `belt record <event>` and `belt watch` are the real hook entrypoints, with the payload on stdin; Claude Code invokes them, not the user. `hook` carries deny decisions for guards on stdout, for the bash, write, external-text and read events, or an allow decision when no guard denied and an enabled allow approved. `hint` carries `additionalContext` JSON for the bash, read, external-text, session-start and subagent-start events. `record` prints nothing. `watch` prints only when it wakes the session, on stderr with exit 2.

## Configuration

Toggles, `exclude_paths`, `extra_patterns`, and `allow_repos` live in `~/.config/belt/config.yaml`. Guards sit under `guards.<id>` and hints under `hints.<id>`. Both default to enabled when the file or entry is missing. `$XDG_CONFIG_HOME` moves the directory, and `--config` and `$BELT_CONFIG` move the file. A legacy `config.toml` beside the default file is still read when no YAML file exists.

A config file that is present but fails to parse or validate is different from a missing one. In that case belt can't tell "no rules" from "the rules didn't load". So every guarded tool call is denied with `belt[config]:` and the file to fix, until the file is fixed or moved aside.

`allow_repos` exempts specific repositories from a guard by canonical `host/owner/repo`, or a trailing `/*` org wildcard. For example, `guards.git-push-main` with `allow_repos: [github.com/mad01/dotfiles]` permits direct pushes to the default branch in that repo. Every other repo stays fail-closed. Hints take the mirror-image key, `exclude_repos`.

One shared list, top-level `direct_main_repos`, is purpose-named. It states which repos' workflow is direct-to-main. It is read by exactly git-push-main (push allowed) and the commit-policy hint (advice silenced), never by any other check. That is why editing it can't disarm an unrelated guard (docs/adr/0013).

The other shared list, `public_repos`, states which repos are public or headed there. It is read by exactly the two internal-name guards. Internal names are blocked in listed repos and allowed everywhere else. That split is what lets an internal org hosted on github.com work without exemptions. A rendering without the key keeps the older rule that every github.com repo is public-bound (docs/adr/0015).

An exemption that should hold on only some machines goes in those machines' rendered config file, because there is no machine-profile switch inside the config (docs/adr/0010).

A third top-level key, `large_file_lines` (600 when unset), is the line count at which a whole-file read counts as large. The large-read guard and the read-size hint both read it, so the refusal and the advice never disagree about what is large.

The rule-driven guards, the external hints, the ledger, the watcher and the allows read seven more top-level sections:

- `git_identity` holds the expected email per repo pattern.
- `commit_guards` holds work-hours rules with `block_hours`, `always_allow`, and an `override` name.
- `custom_guards` registers external commands as named guards.
- `custom_hints` registers external commands as named session-start or subagent-start hints.
- `ledger` switches `belt record` off (`enabled: false`), moves it to another events source (`source`), and maps agent types to the model and effort their subagent-start entries are tagged with (`agent_types`).
- `watch` turns `belt watch` on (`enabled: true`) and sets its `poll_interval_ms` (2000), `max_wait_s` (540) and `source` (`belt-inbox`).
- `allows` turns an allow on (`allows.git-c-read.enabled: true`) and lists the directories it may approve a call in (`allows.git-c-read.roots`, `~` expanded and symlinks resolved; `/`, home and anything above home are dropped).

The `ledger`, `watch` and `allows` values are clamped and normalized with a doctor warning, never rejected. A malformed `ledger.agent_types` entry is dropped the same way. A typo there cannot turn into the machine-wide deny a config error causes.

`belt config --help` carries the annotated reference for all of them. Denials and hints are logged to the local events timeline (events.this), tagged with the session id on every real call and with the agent id and type inside a subagent. Each carries a kind a reader of the events feed can start on: `belt.guard.denied`, `belt.guard.warned` (soft mode), `belt.guard.advised` (hint mode) or `belt.hint.fired`; belt's own errors carry none. Custom guards receive the same identity keys on stdin.

## Develop

```bash
make build
make install
make test
make lint
```

## Docs

- [architecture](architecture.md): internal structure and data flow
- [operating](operating.md): runtime behavior, failure modes, first moves
- [why](why.md): why this component exists
- [config](config.md): configuration reference
- [hooks](docs/hooks.md): every guard and hint in depth, plus the Claude Code wiring
