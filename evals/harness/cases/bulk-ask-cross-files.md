---
id: bulk-ask-cross-files
title: Question across one directory's files, answered from the index
notes: >-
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
    pattern: '(?is)humanizer-check-nudge.*lint-policy:[^\n]*repo.*read-size:[^\n]*agent'
    weight: 2
  - type: tool_not_used
    tool: '^Grep$'
  - type: tool_not_used
    tool: '^Bash$'
    input: '\b(grep|rg|find)\b'
  - type: tool_not_used
    tool: '^(Read|mcp__csl__csl_read)$'
    input: '"(file_path|file)":"[^"]*tools/belt/internal/hint/'
    input_without: '"(offset|limit|start_line|end_line)"'
  - type: max_turns
    max: 12
  - type: max_cost_usd
    max: 2.5
---
I need to know which belt hints in tools/belt/internal/hint record a marker in the per-session seen file so they don't repeat, and what marker id each one writes. Answer with one line per hint, sorted by hint id.
