# ADR-0046: cards replaces each control character in the text it draws with a space

**Date:** 2026-11-21
**Status:** Retired

`tools/cards` left this repository, and nothing in the repo implements
this decision any more.

**Scope:** `tools/cards`: `internal/protocol` (Decode and Sanitize),
`internal/frame`, `internal/feedview`, `internal/listview`,
`internal/boardconfig` (the board and panel titles). Recorded from
the code on 2026-12-06; the decision is older.

## Context

cards draws text that producers send on stdin. That text often comes from
untrusted sources, such as pull request titles and commit messages. A
control character is what a terminal escape sequence needs to start: the
escape character sits in C0, and the one-byte Control Sequence Introducer
sits in C1.

cards also draws text that comes from the terminal: the filter query,
typed or pasted. A C1 code point can arrive as a key's text.

The alternatives were not recorded.

## Decision

- `protocol.Sanitize` replaces each control character with a space: C0
  (U+0000 to U+001F), delete (U+007F) and C1 (U+0080 to U+009F), the set
  `unicode.IsControl` reports.
- Decode applies it to the free text it keeps: the span text in card and
  header lines, a card's match text, and an action's label and emit name.
  A new text field goes through `protocol.Sanitize`.
- Two fields pass verbatim, control characters included, and are never
  drawn. A card's id is a key: kept as sent, two ids stay apart, and an
  emit action reports the id the producer sent. A run action's argv is
  executed.
- A UI sanitizes the other text it draws: a footer message, since an error
  can quote producer input, and the filter query, both for typed keys and
  for pasted text.

## Consequences

- No producer can send a terminal escape sequence through cards. A
  producer colors text only through the protocol's named colors.
- Tabs and line breaks in card text show as spaces. A line break in pasted
  text becomes a space too, and list mode then drops every space from a
  paste, since its filter is one word.
- What would make the decision worth revisiting was not recorded.

## Amendment (2026-12-11)

A span's `link` is free text Decode keeps, so it goes through
`protocol.Sanitize` too. It is not drawn: `internal/render` writes it
inside a hyperlink escape sequence, which is why it also has a scheme
rule (ADR-0059).
