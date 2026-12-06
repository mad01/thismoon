# upgrade-note: skill-only recipe

Ships the upgrade-note agent skill (`SKILL.md`) from the repo-root
`skills/upgrade-note/` dir. The skill fixes what to collect before writing an
upgrade note, `docs/upgrade-notes/<id>.yaml`, when a note is needed, and the
form of the note. Skill-only: there is no companion binary, package, or
service. `make notes-check` checks the form: it runs `ralph notes check` at
the ralph version the root `Makefile` pins.

This recipe is consumed remotely: a machine's ralph config declares a
`[[recipe_sources]]` stanza pointing at this repo (source name `thismoon`),
and ralph merges the recipe with the identity `thismoon/upgrade-note`.

## What it links

- `~/.claude/skills/upgrade-note` for Claude Code.
- `~/.agents/skills/upgrade-note` for Codex.

## Changing the form

The form lives in three places that must agree: the `ralph notes` command
(its check, pinned by `RALPH_VERSION` in the root `Makefile`),
`docs/upgrade-notes/_header.md`, and the rules in
`skills/upgrade-note/SKILL.md`. A new rule lands in ralph first. Then one pull
request here moves the pin and updates the header and the skill. The page
`docs/UPGRADING.md` picks up a header change at the next release.
