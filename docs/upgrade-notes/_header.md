# Upgrading

Steps to run on a machine that already has the thismoon tools, newest first. `ralph up` pulls main and rebuilds, but it cannot run an import, add a hook entry to a private settings template, or order two merges. A change that needs such a step adds an upgrade note in the same pull request (root `CLAUDE.md`, "Shipping a change to machines"). A doctor check backs the note when the missing step is detectable.

Notes name this repo and the consuming repo's Claude settings template only. The machine-private wiring itself stays in the consuming repo (docs/adr/0006). After any `ralph up`, check the service's `/version`: ralph can report ok while an old binary keeps running.

`ralph notes generate` rebuilds this page from the note files in `docs/upgrade-notes/` at every release. Between releases, the newest notes are only in that folder.

## Finding your notes

Which notes to read depends on how you install.

- You follow main through a ralph recipe source, as most machines do: every `ralph up` pulls main and builds from source. When `ralph up` moves the source to a new commit, ralph 0.5.0 or later prints the notes that commit brought. To list them again, run `ralph notes show --source <source name>`, with the name the source has in your ralph config. Read every note dated after your last update. `<name> version -o json` prints the `build_time` of the build you run.
- You install releases, with `go install` or a tarball. In a checkout of this repo, list the notes of your component between the version you had and the one you have now:

```sh
ralph notes show --component <name> --from <old version> --to <new version>
```

`<name> version -o json` prints the `version` of the build you run. A release that no note names needs no steps.

The older entries at the end of the page predate the note files and have no `Since:` line; compare their date with the date of the release you had.

## Reading an entry

Each entry has a heading with the date, the components and a title, then these lines:

- `Change:` the pull request and what changed.
- `Run:` what to run. When the steps differ, a "With ralph:" part and a "Without ralph:" part.
- `Verify:` a command, and the output that shows the step worked. It also passes on a machine where the step was already done.
- `Since:` each component with the first release that carries the change, for example `present 1.31.0`. It reads `present unreleased` until that release exists. It reads `main only` when no component release carries the change, as with a change to a recipe: a machine that follows main has it, and no release ever will.

## Adding a note

A pull request that needs a step on machines that already have the tools adds one note file, `docs/upgrade-notes/<id>.yaml`. Examples: an import, a new hook entry in the consuming repo's settings template, a state file that moves, an ordered `ralph up`. A change that needs no step adds no note.

```yaml
id: present-key-renamed      # the file name without .yaml
date: 2026-12-01             # the day the change lands
components: [present]
since: [present unreleased]  # the release step writes the version
title: a config key is renamed
change: |
  thismoon #<number>. What is different on the machine after the change.
run: |
  With ralph: `ralph up`. Without ralph: `make -C services/present install`.
verify: |
  A command, and the output that shows the step worked.
```

`since` holds one item for each component whose release carries the change: `<component> unreleased` at merge, or `main only` when no release carries it.

`make notes-check` checks the form of every note. It runs `ralph notes check` at the ralph version the `Makefile` pins, so it needs no ralph install. The check also fails a `since` item that names a component missing from `release-please-config.json`; a retired component stays valid through the `Makefile`'s retired list. CI runs this target. The pull request does not touch this page. The `upgrade-note` skill walks an agent through writing a note.

## When a component is released

The release step runs `ralph notes fill <component> <version>`, which writes the version into every note that reads `<component> unreleased`. It fills only the notes the release commit held, so a note merged after it waits for the next release. Then `ralph notes generate` rebuilds this page, also when no note was filled, so a `main only` note reaches it too. From a checkout, `make notes-fill COMPONENT=<name> VERSION=<X.Y.Z>` and `make notes-generate` do the same with the pinned ralph.
