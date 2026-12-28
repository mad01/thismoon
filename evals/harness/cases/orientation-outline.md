---
id: orientation-outline
title: Orient in a package with a short answer
notes: Budgets are estimates; no run of this case has been measured yet.
workspace: repo:thismoon
timeout: 300
max_turns: 15
disallowed_tools: [Edit, Write, NotebookEdit, "Bash(git push:*)"]
graders:
  - type: llm
    rubric: >-
      The answer names at least three of the packages under
      services/moondb/internal (agentfile, cli, client, derive, gitlink,
      importer, ingest, jsonl, mcpserver, patch, query, record, scorecard,
      server, spool, store, trace) and says what each named one does. It is a short orientation, not a file-by-file dump.
  - type: max_turns
    max: 8
  - type: max_cost_usd
    max: 2.5
---
I'm new to services/moondb in this repo. Give me a short orientation: the main packages under services/moondb/internal, the central types, and how they fit together. Keep it under 15 lines.
