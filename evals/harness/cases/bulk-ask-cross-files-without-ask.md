---
id: bulk-ask-cross-files-without-ask
title: Question across one directory's files with csl_ask and the csl ask CLI denied
notes: >-
  Budgets are estimates; no run of this case has been measured yet.
  The without-ask arm of bulk-ask-cross-files: same prompt and graders,
  csl_ask and the csl ask CLI denied and its tool_used grader dropped.
workspace: repo:thismoon
timeout: 300
max_turns: 15
disallowed_tools: [Edit, Write, NotebookEdit, "Bash(git push:*)", mcp__csl__csl_ask, "Bash(csl ask:*)"]
graders:
  - type: regex
    pattern: '(?is)history\W+[^\n]*(every|all).*inflight\W+[^\n]*(current|working).*why\W+[^\n]*path'
    weight: 2
  - type: tool_not_used
    tool: '^Grep$'
  - type: tool_not_used
    tool: '^Bash$'
    input: '\b(grep|rg|find)\b'
  - type: max_turns
    max: 12
  - type: max_cost_usd
    max: 2.5
---
Which moondb subcommands in services/moondb/internal/cli take a --worktree flag, and which checkout does each one use when the flag is left out? Answer with one line per subcommand as "name: checkout", sorted by name.
