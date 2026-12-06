---
name: decision-records
description: Record a design decision once, in an Architecture Decision Record under docs/adr/, and point at it from the code with a short reference instead of repeating the reason in comments. Use when writing or amending an ADR, when a code comment explains a decision that spans files, when adding decision records to a repo that has none, when auditing a repo's rationale comments, or when reviewing a diff that adds a long "why" comment.
---

# Decision records

An Architecture Decision Record (ADR) holds the reason for a design
decision. The code holds a short pointer to it. Each decision is written
down once.

## Where a reason goes

| A comment that gives a reason | Where it goes |
|---|---|
| Says what the next line already says | Delete it. |
| No longer matches the code | Fix it or delete it. |
| Explains one spot, in a few lines, and is written nowhere else | It stays as a comment. |
| Explains a decision that two or more places repeat | One record, and a pointer at each place. |
| Explains a decision that is hard to reverse, surprising without context, and a real trade-off | One record, and a pointer where a reader would undo it. |
| States a rule a test could enforce | Write the test. The record says why, the test keeps it true. |
| Describes behaviour a user sees | The user docs. |

Short local comments are not a problem to solve. Do not ban comments and
do not move a one-line reason into a record. A note at the point of edit
is what stops the next reader, or the next agent, from undoing a
workaround.

### Keep it rare

Most changes add no record and no pointer. A bug fix, a rename, a
refactor or a routine choice needs neither. If nobody would ask "why is
it like this", there is nothing to write.

- A repo ends up with a handful of records, not one per pull request.
- One decision gets a pointer at the few places a reader would undo it,
  not on every line it touches.
- When in doubt between a record and a short comment, write the comment.
  It can become a record the day a second place needs the same reason.

## The record

One file per decision: `docs/adr/NNNN-short-slug.md`. `NNNN` is the next
free number, zero-padded to four digits. Numbers are never reused. A repo
that already keeps its records somewhere else (a root `adr/`, a
component's own `docs/adr/`) keeps that place.

```markdown
# ADR-NNNN: the decision as one plain sentence

**Date:** YYYY-MM-DD
**Status:** Accepted

**Scope:** `path/or/component`. Amends ADR-NNNN.

## Context

What forced a choice. The facts a reader needs, and the options that
were on the table.

## Decision

What was chosen, stated as rules the code follows.

## Consequences

What this costs, what it rules out, and what would make it worth
revisiting.
```

- The title states the decision, not the topic. "Uninstall hooks run
  only when a recipe is gone entirely", not "Uninstall hooks".
- The Scope line names the packages or folders the decision governs, and
  the records it amends. In a public repo, leave out ticket ids and
  anything private.
- A record is as long as the decision needs. A small one is three short
  sections of two lines each.
- Old records in a shorter form stay as they are. New ones use this
  form.

### Write only what is known

A record states facts. Take them from the code, its comments, the git
history, the repo's docs and the user. When the options that were turned
down are not written anywhere, say "the alternatives were not recorded".
Never fill the gap with a likely story: a wrong record misleads more than
a missing one.

A record written after the fact says so in its Scope line: "Recorded
from the code on YYYY-MM-DD; the decision is older."

## The pointer

In code, docs and `CLAUDE.md`, a pointer is the path with the number and
no slug:

```
docs/adr/0007
```

Inside a record, another record is `ADR-0007`. A record that lives in
another repo is the repo name and then `ADR-0007`, in code as well, so
the check does not read it as a local pointer: `thismoon ADR-0012`.

One form means one search finds every use, and a renamed slug breaks
nothing. Do not write `ADR 7`, `ADR-7` or a path with the slug
(`adr/NNNN-some-slug.md`) in code.

Two cases widen the form:

- A component that keeps its own records has its own numbers. Point at
  one with its path from the repo root:
  `tools/suspenders/docs/adr/0001`. A bare `docs/adr/0001` means the
  root folder.
- A markdown link keeps the file name, because the link has to resolve:
  `[layering](docs/adr/0006-recipe-layering-and-platform-deps.md)`. The check then looks
  for that exact file.

A pointer comment keeps the local rule, and drops the story:

```go
// Before: the rule and its whole reason, repeated in four files.
// Uninstall hooks run only when the recipe is gone entirely. A partial
// orphan (the recipe is still present but one artifact was dropped) must
// not fire them, because ... (six more lines)

// After: what holds here, and where the reason lives.
// Uninstall hooks run only when the recipe is gone entirely
// (docs/adr/0003).
```

- Keep the words that say what must hold at this spot. A bare
  `// see docs/adr/0003` tells the reader nothing until they open it.
- Put a pointer where a reader would otherwise "fix" the code. Not on
  every line the decision touches.
- A repo's `CLAUDE.md` invariant can carry the same pointer. The
  invariant is the rule, the record is the reason.

## The check

Pointers go stale without a check. Each repo that uses pointers has a
test, run with the normal test suite, that fails when:

1. a `docs/adr/NNNN` pointer names a number with no record file, or
2. a record whose status starts with `Accepted` has no pointer from
   outside `docs/adr/`, or
3. two record files share a number.

A record with no code site (a build target, a repo layout) is pointed at
from `CLAUDE.md` or the docs. That counts.

Test fixtures and generated files (a changelog, eval cases, sample
trees in tests) can hold text that looks like a pointer. The check skips
them through one short list of path patterns, kept in the check itself.

The three rules are the contract. Each repo writes the check in its own
test language: a Go test, a Swift test, a Node test, or a shell script
the Makefile calls. It then runs in that repo's normal test command and
in its CI, with nothing extra to install. Keep it to those three rules. The
Go version in the `ralph` repo (`internal/adrcheck`) is the one to model
on: a function over a file tree, tested against small in-memory trees,
plus one test over the real repo.

## When a decision changes

- When a detail moves, add a section `## Amendment (YYYY-MM-DD)` at the
  end and set the status to `Accepted, amended YYYY-MM-DD`. Leave the old
  text in place.
- When the decision is replaced, write a new record. Set the old status
  to `Superseded by ADR-NNNN`, and move the pointers to the new number.
- When the decision is gone, set the status to `Retired` with one line on
  why, and remove the pointers.

The record changes in the same pull request as the code.

Read a record's status before you rely on it. A superseded record is
history, not a rule.

## Changing code in a repo that has records

1. Before you edit, look for a pointer in the comments around the code.
   Then search the records for the package or folder you will touch (the
   Scope line names it). Search for `adr` without case, not for one
   form: older code may write `ADR-0007` or `ADR 7` where new code writes
   `docs/adr/0007`. A pointer in a file's header comment covers the whole
   file.
2. Open and read each record a pointer names, status first. A keyword
   search over `docs/adr/` does not replace this: the pointer says which
   record governs the spot. A superseded or retired record is history.
3. If the change fits the record, make it, and keep the pointer comment
   true: it moves with the code it describes.
4. If the change goes against the record, stop and ask in one line. Name
   the record and what the change would break. Never "fix" the code to
   match your own idea.
5. If the user confirms the decision is changing, change the record in
   the same change (next section), and update each pointer comment whose
   local rule moved.
6. If the change extends or refines a decision without going against it
   (a new rule under it, a new case it now covers), amend the record in
   the same change. Nobody has to ask for this. Before you report done,
   go back to each record you read and check its Decision section
   against what you changed.
7. If the change makes a new decision that passes the tests in "Where a
   reason goes", write its record in the same change. Do not leave the
   reason in a long comment to move later.
8. Run the repo's pointer check before you report done, when the repo
   has one.

A reviewer looks for three things:

- a new long reason in a comment,
- a pointer whose local rule no longer matches the code,
- a changed decision with an unchanged record.

## Bring a repo onto this

1. **List** the comments that give a reason. One `csl_ask` over the
   source does it: ask for path, line and a one-line paraphrase.
2. **Group** them by decision. A decision that shows up in two or more
   places, or that passes the three tests, is a candidate. The rest stay
   as comments.
3. **Read** every comment of a candidate yourself before writing. The
   list came from a cheap reader, and a record must be right.
4. **Write** one record per candidate. Start with the largest group.
5. **Swap** each repeated comment for a pointer comment.
6. **Add** the check and run the tests.
7. **Link** the repo's `CLAUDE.md` invariants to their records, and add
   the section below.

Do it in slices: the check and the first few records, then the rest.

### The section each repo's CLAUDE.md gets

The global rules tell an agent to follow pointers. The repo's own
`CLAUDE.md` says where the records are and how to run the check. Use
this text, with the repo's check command and paths filled in:

```markdown
## Decision records

The reason for a design decision is written once, in `docs/adr/NNNN-slug.md`.
Code, docs and this file point at a record as `docs/adr/NNNN`. A record
in another repo is its repo name and then `ADR-NNNN`.

- Before you change code, open the record behind any pointer near it
  (`docs/adr/NNNN`, or `ADR-NNNN` in older code), and check `docs/adr/`
  for records whose Scope names the package.
- A change that goes against a record stops for a question. A change
  that extends or refines a decision amends its record in the same pull
  request.
- Most changes need no record and no pointer. A reason that two places
  would repeat, or a decision that is hard to reverse, surprising and a
  real trade-off, gets a record. A short reason for one spot stays a
  comment.
- `<check command>` fails on a pointer with no record and on a record
  with no pointer. Run it with the tests.
```

Keep the section this short. The record format and the rest of the
method stay in this skill, so the repo holds no second copy.

## Why this shape

No study compares inline reasons with decision records, so this rests on
weaker evidence. Treat it as a working rule.

- Comments mostly change with their code, so short local ones are worth
  keeping (Fluri, Würsch and Gall, 2007).
- About one link in ten inside code comments is dead, and few are ever
  repaired, which is why pointers get a check (Hata and others, 2019).
- Wrong documentation hurts a language model's reading of code far more
  than missing documentation does (Macke and Doyle, 2024). A stale
  record is worse than none.
- "Document each design decision exactly once", and point at it from
  elsewhere (Ousterhout, *A Philosophy of Software Design*, 16.4).
- The three tests for when to write a record come from Matt Pocock's
  `skills` repo. His advice to ban comments is not followed here.
