---
name: upgrade-note
description: Write or check an upgrade note for the thismoon repo, a YAML file in docs/upgrade-notes/ that tells a user what to run on a machine that already has the tools. Use when a thismoon change needs an import, a hook entry, a state move, a leftover removed or an ordered ralph up; when asked "does this need an upgrade note"; or when reviewing a note someone else wrote.
---

# Upgrade notes

An upgrade note tells a user what to do on a machine that already runs the
tools. `ralph up` pulls main and rebuilds, but it cannot run an import, add a
hook entry to a private settings template, or order two merges. This skill
turns one change into one note file, the same way every time: fill in the
input, decide whether a note is needed, write the file, then check it.

A note is one file, `docs/upgrade-notes/<id>.yaml`. The pull request adds that
file and never edits `docs/UPGRADING.md`: the release step rebuilds that page
from the notes.

## 1. Fill in the input

Collect these facts from the diff and the pull request before writing a word
of the note. A field you cannot fill is a question to answer, not a blank to
skip.

```yaml
id: srtspec-srt-run-moves  # lowercase, digits and dashes; becomes the file name
date: 2026-11-14           # the day the change merges
components: [srtspec, speak]   # every component or recipe the user sees change
pr: 500                    # pull request number
title: the srt-run launcher path moves to the srtspec recipe
change: >                  # what is different on the machine, and what is not
  The srt-run shim moves from the speak recipe to the srtspec recipe.
  Its path and command line are unchanged.
who: everyone              # or the condition that makes the step needed
when: any time             # order constraint, such as "before the first ralph up"
steps:                     # what a ralph user runs, in order
  - run: ralph up
  - run: delete ~/code/bin/srt-run.bak.<timestamp>
    note: the backup link points at a file that is gone
steps_without_ralph: []    # only when they differ from steps
skipped: >                 # what happens on a machine that misses the step
  a dangling backup link stays in ~/code/bin
verify:
  command: readlink ~/code/bin/srt-run
  expect: ends in recipes/srtspec/srt-run.sh
  passes_when_already_done: true     # must be true; rewrite the check if not
since: [main only]         # <component> unreleased per component, or main only
detectable: false          # can a doctor check see a machine that missed the step?
```

`since` at merge time is `<component> unreleased` for a component whose
release will carry the change, and `main only` when no component release
carries it, as with a change to a recipe. The release step writes the version in later, once the
release exists (`docs/RELEASING.md`, "Upgrade notes").

## 2. Decide whether a note is needed

A note is needed when a machine that only runs `ralph up`, or only installs
the new release, ends up broken, different, or carrying leftovers:

| The change | Note |
|---|---|
| Needs a command run once: an import, a forced rebuild, a cleanup run | yes |
| Needs a hook, MCP or settings entry added, moved or removed in the consuming repo | yes |
| Moves state, or needs state cleared before the apply | yes |
| Leaves a link, an agent or a registration behind | yes |
| Needs two merges or two applies in a fixed order | yes |
| Changes output or a default that scripts or settings depend on | yes |
| Needs only a new agent session or a service restart ralph already does | no |
| Adds a feature with a safe default | no |
| Changes docs, tests or internals only | no |

When the answer is no, stop and report `needed: false` with the reason.

## 3. Write the note file

Create `docs/upgrade-notes/<id>.yaml` from the input:

```yaml
id: <id>
date: <date>
components: [<components>]
since: [<component> unreleased]
title: <title>
change: |
  thismoon #<pr>. <change>
run: |
  <who>. <steps> <skipped>
verify: |
  `<verify.command>` <verify.expect>.
```

When `steps_without_ralph` is set, `run` has two parts, "With ralph:" and
"Without ralph:". Write `change`, `run` and `verify` as `|` blocks, so colons
and backticks need no quoting. `_header.md` in the same folder shows the form
with comments, and the other note files there are worked examples.

The release step renders the note as a heading,
`## <date> <components>: <title>`, then `Change:`, `Run:`, `Verify:` and
`Since:` lines. Write `title` so it reads well at the end of that heading.

Rules the note must meet:

1. The file name is `<id>.yaml`, and `id` uses only lowercase letters, digits
   and dashes. No other note has the same `id`.
2. `date` is a real date in the form `YYYY-MM-DD`.
3. `id`, `date`, `components`, `since`, `title`, `change`, `run` and `verify`
   are all set and not empty. The file holds no other keys.
4. `change` names the pull request as `#<number>`.
5. Each `since` item is `<component> unreleased`, `<component> X.Y.Z` or
   `main only`. The component is one `release-please-config.json` releases,
   or one on the `Makefile`'s retired list. When `main only` is used, it is
   the only item in `since`. The check does not catch a mix, so read for it.
6. `run` says who needs the step when it is not everyone, and gives commands
   to paste, not a description of them. A hand edit of a file has no command:
   then name the file, the key or line before the edit, and the same key or
   line after it, so the reader can copy the result.
7. `verify` is a command plus the output to look for, and it also passes on a
   machine where the step was already done.
8. The note names this repo and the consuming repo's settings template only.
   Machine-private wiring stays out (`docs/adr/0006`).
9. No em dashes, short sentences, the same word for the same thing.

The root `CLAUDE.md` asks for two more things in the same pull request: the
same steps in the pull request body, and a doctor check when a missed step is
detectable. The author of the change adds that check, in the component's own
doctor command. When the check needs code the change has not written yet,
report it as `needed, not added` and say what it must detect.

When the change breaks a setup that worked before (a renamed or removed
config key, command or flag), its commit is `feat!:` or carries a
`BREAKING CHANGE:` footer, which bumps the component's major version
(`docs/RELEASING.md`). Say so in the report: the release job then writes that
major version into `since`.

Then report the result in this shape:

```yaml
needed: true
reason: the backup link is left behind and a consuming hook may name the old build
file: docs/upgrade-notes/srtspec-srt-run-moves.yaml
note: |
  id: srtspec-srt-run-moves
  ...
pr_body: the same steps, in one or two lines
doctor_check: exists | added | needed, not added | not detectable
breaking: false            # true when the commit must be feat!: (major bump)
checked: make notes-check passes
```

## 4. Check it

From the repo root:

```bash
make notes-check
```

It runs `ralph notes check` at the ralph version the `Makefile` pins, through
`go run`, so it needs Go and `jq` but no ralph install. It prints each problem
as `<file>: <rule>` when a note breaks rules 1 to 5. An unknown key or a wrong
type shows up as a YAML error that names the file and stops the check. CI runs
it on every pull request. Rules 6 to 9 need a reader: run the `run` and `verify` steps on a
machine or in a scratch home, and confirm `verify` fails before the step and
passes after it.

Do not run `make notes-generate` in the pull request. The page is rebuilt at
release, so a pull request leaves `docs/UPGRADING.md` alone.

## After a release

Nothing to do by hand. When a component is released, a release job writes the
version into each note that read `<component> unreleased` at the release
commit. It rebuilds `docs/UPGRADING.md` on every release, so a `main only`
note reaches the page too. When a note or the page changed, it lands them in a
`docs:` pull request that merges itself. If that job fails, do the same from a checkout in a `docs:` pull
request: `make notes-fill COMPONENT=<name> VERSION=<X.Y.Z>` for each released
component, then `make notes-generate`.

## How users see a note

A user who follows main with ralph 0.5.0 or later sees the new notes as hints
after `ralph up` moves the thismoon source to a new commit. `ralph notes show`
lists them again. Everyone else reads `docs/UPGRADING.md`.

## Reviewing a note someone else wrote

Rebuild the input from the note. Every field in step 1 must be answerable
from the note text alone. A field you cannot fill is the review finding:
"the note does not say who needs this", "verify gives no expected output".
