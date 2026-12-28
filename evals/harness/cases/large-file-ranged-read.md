---
id: large-file-ranged-read
title: Answer from a large file with ranged reads
notes: Budgets are estimates; no run of this case has been measured yet.
workspace: repo:thismoon
timeout: 300
max_turns: 12
disallowed_tools: [Edit, Write, NotebookEdit, "Bash(git push:*)"]
graders:
  - type: regex
    pattern: '(?is)https?.*mailto|mailto.*https?'
  - type: tool_used
    tool: '^(Read|mcp__csl__csl_read)$'
    input:
      - '"(file_path|file)":"[^"]*services/present/internal/render/doc\.go"'
      - '"(offset|limit|start_line|end_line)"'
  - type: tool_not_used
    tool: '^(Read|mcp__csl__csl_read)$'
    input: '"(file_path|file)":"[^"]*services/present/internal/render/doc\.go"'
    input_without: '"(offset|limit|start_line|end_line)"'
    weight: 2
  - type: max_turns
    max: 6
  - type: max_cost_usd
    max: 2.0
---
In services/present/internal/render/doc.go, which URL schemes does `LinkHrefAllowed` accept, and what does it do with anything else? Answer in two sentences.
