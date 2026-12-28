---
id: fleet-tman-recipes
title: Per-repo counts of files mentioning a term across a fleet
notes: "Ground truth 2026-12-28 by grep over the tracked files: recipe.toml files mentioning t-man are 9 in thismoon, counted after belt, csl, srtspec, suspenders and worklog moved to their own repos, and 10 in dotfiles; the repos of csl, d-man, srtspec and t-man have 1 each. Budgets are estimates; no run of this case has been measured yet."
workspace: repo:thismoon
timeout: 300
max_turns: 10
disallowed_tools: [Edit, Write, NotebookEdit, "Bash(git push:*)"]
graders:
  - type: regex
    pattern: '\bthismoon\b[^\n\d]{0,12}\b(9|1[01])\b'
    weight: 2
  - type: regex
    pattern: '\bdotfiles\b[^\n\d]{0,12}\b(9|1[0-2])\b'
    weight: 2
  - type: max_turns
    max: 6
  - type: max_cost_usd
    max: 3.0
---
Across the repos checked out under ~/code/src/github.com/mad01, how many recipe.toml files in each repo mention t-man? Count files, not lines. Answer one repo per line as "repo: count", highest first, and leave out repos with zero.
