# Harness eval

Runs fixed tasks through `claude -p` with your real hooks and MCP servers loaded. Each run is scored on its outcome and on what it cost in turns, tokens, dollars and tool calls. Run it before and after a change to the harness and compare the two runs. `claude plugin eval` can't do this job because MCP tools are unavailable inside its runs.

## Running it

Run from the repo root. Every run is paid: a fresh session on the default model costs about a dollar before it does any work. One rep of all 17 cases should cost $22 to $32. The worst case is $85, 17 cases at the $5 per-run cap. `-max-total-usd` (default $20) stops the run before the next case once it has spent that much, so raise it for a full rep.

```
go run ./evals/harness -list                      # the cases, no claude
go run ./evals/harness -case where-defined        # one case, one rep
go run ./evals/harness -case a,b -reps 3          # several cases and reps
go run ./evals/harness -model haiku -effort low   # override model and effort
go run ./evals/harness -report 20261026-191500    # re-render a summary
go run ./evals/harness -compare <runA> <runB>     # per-case deltas
go run ./evals/harness -profile csl-cli -case fleet-cobra-repos   # a workspace with the csl CLI only
```

Each case run is its own session: the runner strips the variables that would nest it in the calling session or set effort behind its back. It also strips the Rex ones, whose hook would have the run rename the caller's pane. It passes `--max-turns` from the case and `--max-budget-usd` as a hard cap. The session is kept like any other, so moondb can read its transcript and the row's scorecard has tokens, cost, searches and reads; eval sessions show up in `claude --resume` under the workspace directory. The runner sets `MOONDB_SESSION_TAGS=eval`, so moondb marks every eval session with the `eval` tag. Ctrl-C, SIGTERM and SIGHUP stop the current case, kill claude's whole process group, tear down the workspace and write the rows so far.

## Profiles

`-profile` picks what the runs have for code search, so the same cases measure a workspace with csl against one without it. Every profile but `full` denies the thismoon CLIs (`-deny-clis`, a comma-separated list; add a workspace's own CLI there to keep it out of the measurement), except the one the profile is about.

- `full` (the default) is your session as it is: every MCP server, hook, and CLI.
- `csl-mcp` registers csl alone through `--strict-mcp-config`, keeps the csl CLI on PATH as a set-up machine has it, keeps your hooks, and appends the steer file to the system prompt.
- `csl-cli` registers no MCP server, allows `Bash(csl:*)`, keeps your hooks, and appends the steer file.
- `grep` registers no MCP server, turns every hook off, denies csl, and tells the model it has only the built-in tools: the baseline, where every search is a filesystem walk.

The csl steer file (`-steer-file`, default `~/.claude/CLAUDE.csl.md`) is the csl rules fragment a workspace CLAUDE.md imports. The csl recipe in [mad01/code-search-local](https://github.com/mad01/code-search-local) links it there from that repo's `claude-md.md`; without the link, name a copy with the flag. The two csl profiles add one line under it saying which form of csl the session has. `-no-grep` also denies Grep and Bash grep, rg, ugrep and find in the two csl profiles. It compares the steered run with the forced one.

Cases grade on outcome whatever the profile. Each row counts `csl` calls (MCP tools and CLI runs, subagents included). It also records claude's CPU seconds (its own plus the children it waited for). A summary or compare then shows whether the steer took and what the search cost the machine. The `fleet-*` cases ask questions across every checkout under one directory; they are the ones the profiles are for. The profile, steer file and `-no-grep` are recorded in `run.json`.

## Workspaces

- `repo:<name or path>` runs in the canonical checkout, so it also denies edit tools, git write verbs and the csl repo tools.
- `worktree:<name or path>` cuts a worktree on a throwaway `eval/<id>-<stamp>` branch under `~/.cache/harness-eval/worktrees/<repo>/`, locked with the runner's pid, and removes both afterwards. A run's start removes only the worktrees under that root whose locking runner has died, and their branches.
- `tmpdir` is an empty temp directory.

Every case is denied the worklog and GitHub tools that write, on top of its own list. For repo and worktree cases the runner compares the canonical checkout's HEAD, branch and status before and after. Any change is an error on the row.

## Adding a case

One markdown file in `cases/`, named after its id: YAML frontmatter, then the prompt. Unknown keys fail the load, and `go test ./evals/harness/` loads every case.

```
---
id: where-defined
title: Find where a Go function is defined
notes: Where the budgets come from.
workspace: repo:thismoon
timeout: 300                  # seconds
max_turns: 12                 # passed to claude
permission_mode: acceptEdits  # optional; edits outside /tmp need it
allowed_tools: [Read]         # optional; replaces the profile's allow list
disallowed_tools: [NotebookEdit]
graders:
  - type: tool_used
    tool: '^mcp__csl__csl_search$'
    input: 'sym:'             # one regex or a list that must all match
    weight: 2                 # default 1
---
Where is `CanonicalRepo` defined? Answer with the path and line only.
```

Graders run before teardown. `regex` matches the final answer. `file` checks that a path exists and, with `pattern`, that one of its files matches; the path is relative to the workspace and may be a slash glob where `**` spans directories; `absent: true` on either turns it around (the answer must not match, no file may match). `commit` checks every new commit subject in a worktree. `tool_used`, `tool_not_used` and `tool_before` match tool names, with `input` and `input_without` regexes on the input as sorted-key JSON. They and `max_tool_calls` see only the main session unless `include_agents: true`. `max_turns`, `max_cost_usd` and `max_tool_calls` are budgets. `llm` has a haiku judge read the `rubric` against the answer. The judge loads no setting sources, hooks or auto memory, and writes its reason before its verdict.

## Reading a run

A run writes `runs/<timestamp>/`. `run.json` records the claude version, the model and effort asked for and used, the flags, and the totals. `results.jsonl` has one row per case and rep with the score, each grader's result, usage, main and subagent tool counts, csl calls, CPU seconds and the session id. `streams/` keeps each transcript, and `summary.md` lists the rows, their tool calls, and every failure. The score is the passed share of grader weight. A row passes only when every grader does. An API error result, an unparsed stream line or a changed checkout puts the row in errors. Rows carry the moondb scorecard, or `unavailable`.

Git ignores `runs/`. Copy a settled `summary.md` to `results/<date>-<label>.md` as a baseline. `-compare` totals only the cases both runs have.
