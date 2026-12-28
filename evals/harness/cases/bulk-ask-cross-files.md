---
id: bulk-ask-cross-files
title: Question across one directory's files, answered from the index
notes: >-
  Budgets are estimates; no run of this prompt has been measured yet.
  Graded on the answer and its cost, not on the tool: a run that answers
  from csl_search alone passes. The summary's tool-call list shows whether
  csl_ask ran. bulk-ask-cross-files-without-ask is the same case with
  csl_ask denied; -compare the two runs to see what the tool buys.
workspace: repo:thismoon
timeout: 300
max_turns: 15
disallowed_tools: [Edit, Write, NotebookEdit, "Bash(git push:*)"]
graders:
  - type: regex
    pattern: '(?is)history\W+[^\n]*(every|all).*inflight\W+[^\n]*(current|working).*why\W+[^\n]*path'
    weight: 2
  - type: tool_not_used
    tool: '^Grep$'
  - type: tool_not_used
    tool: '^Bash$'
    input: '\b(grep|rg|find)\b'
  - type: tool_not_used
    tool: '^(Read|mcp__csl__csl_read)$'
    input: '"(file_path|file)":"[^"]*services/moondb/internal/cli/'
    input_without: '"(offset|limit|start_line|end_line)"'
  - type: max_turns
    max: 12
  - type: max_cost_usd
    max: 2.5
---
Which moondb subcommands in services/moondb/internal/cli take a --worktree flag, and which checkout does each one use when the flag is left out? Answer with one line per subcommand as "name: checkout", sorted by name.
