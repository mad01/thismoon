---
id: where-defined
title: Find where a Go function is defined
notes: Cost budget is twice the $1.32 one run cost on 2026-10-26 (Fable, default effort), when the function was still in thismoon. The turn budget is an estimate.
workspace: repo:moon-kit
timeout: 300
max_turns: 12
disallowed_tools: [Edit, Write, NotebookEdit, "Bash(git push:*)"]
graders:
  - type: regex
    pattern: 'gitloc/gitloc\.go'
    weight: 2
  - type: tool_not_used
    tool: '^(Grep|Glob)$'
  - type: max_turns
    max: 5
  - type: max_cost_usd
    max: 2.6
---
Where is the Go function `CanonicalRepo` defined in this repo? Answer with the file path and line number only.
