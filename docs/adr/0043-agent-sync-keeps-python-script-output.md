# ADR-0043: agent-sync keeps the output of the Python scripts it replaced, byte for byte

**Date:** 2026-10-21
**Status:** Accepted

**Scope:** `tools/agent-sync`: the section packages `internal/settings`,
`internal/mods` and `internal/mcp`, and the packages that copy Python's
behaviour for them, `internal/pyjson`, `internal/pypath` and
`internal/gate`. Recorded from the code on 2026-12-06; the decision is
older.

## Context

agent-sync replaced three Python scripts in a private dotfiles repo:
`sync_settings.py`, `sync_mods.py` and `sync_mcp.py`, one per kind of
data. A ralph recipe ran them, and the port was meant to let that recipe
swap one command for the other. The change that added the tool (#255,
2026-10-21) calls it a Go port "with byte parity, so ralph can swap the
scripts for one CLI".

Go's standard calls do not print what Python prints. `encoding/json`
reorders keys and escapes differently from Python's `json` module, and
`strings.TrimSpace` and `strings.Fields` use a narrower whitespace set than
Python's `str` methods.

The alternatives were not recorded.

## Decision

- Each section keeps its script's stdout, exit codes, `claude` calls and
  written bytes, apart from deliberate deviations. The mcp section also
  keeps the script's default paths and stamp file.
- JSON goes through `internal/pyjson`: objects keep their key order,
  values compare with Python's `==`, parsing and its errors follow
  `json.loads`, and printing follows `json.dumps`. `encoding/json` is never
  used for data a script used to write.
- Python's `bool()`, `str()`, `repr()`, `str.strip()`, `str.split()`,
  `str.splitlines()` and `text=True` decoding come from `internal/pyjson`.
  Paths and the text of an `OSError` come from `internal/pypath`. The
  hosts and profiles gates come from `internal/gate`, read as the scripts
  read them.
- Each deviation is listed per section in `tools/agent-sync/CLAUDE.md`.
  The fixture case that shows it says why in the `deviation` field of its
  `case.json`, and holds agent-sync's output in `want/*.deviation` files.
- The fixtures run each case through `cli.Main` and compare stdout,
  stderr, the exit code and any `claude` calls with the script's.

## Consequences

- The tool carries its own JSON and path packages beside Go's.
- A plain Go call in place of a `pyjson` or `pypath` helper changes the
  output.
- The goldens come from the scripts. The settings generator reads its
  script at a pinned commit. The data repo has since deleted the scripts,
  so the mods and mcp generators read them from a checkout of the commit
  before the deletion.
- The report text keeps the scripts' em dash and arrow. The source spells
  them as `string(rune(...))` constants, so the characters stay out of the
  repo.
- What would make the decision worth revisiting was not recorded.
