# ADR-0059: a cards span may carry a link, http or https only, drawn as a terminal hyperlink

**Date:** 2026-12-11
**Status:** Retired

`tools/cards` left this repository, and nothing in the repo implements
this decision any more.

**Scope:** `tools/cards`: `internal/protocol` (the span `link` field and
its rules), `internal/render` (drawing it). Amends ADR-0046.

## Context

A card often names a thing that has a web page, such as a pull request.
Until now a card could only open it through a `run` action. Terminals
have hyperlinks: an Operating System Command 8 (OSC 8) escape sequence
wraps text and names a URL, and a terminal without them shows the text
alone.

ADR-0046 keeps producers from sending an escape sequence: card text is
untrusted, and a producer styles it only through named values. A link is
the first producer value that cards itself writes inside an escape
sequence. It is also the first one a click acts on.

Three options were on the table:

- No link field; producers keep using `run` actions.
- A link field that takes any URL.
- A link field that takes http and https URLs only.

## Decision

- A span has an optional `link`. It is part of the span's style: a span
  that is split, for a wrap or a filter mark, keeps it on every part.
- Decode passes the link through `protocol.Sanitize`, as it does drawn
  text, so no control character reaches the terminal in it. That
  includes the two that end an OSC 8 sequence.
- Decode then accepts only a URL whose scheme is `http` or `https` and
  that names a host. Any other link is a protocol error for the line, as
  an unknown color is.
- Only `internal/render` writes the link, through Lip Gloss
  `Style.Hyperlink`. No other package writes an escape sequence for it.

## Consequences

- The protocol grows one field. Lines without it decode as before.
- A producer cannot make a card open a `file:` or `javascript:` URL, or
  an app's own scheme, with text taken from an untrusted source. A
  producer that needs another scheme uses a `run` action.
- A link can still point at any web host, and the text can say something
  else. The terminal shows the URL on hover, and that is the reader's
  check.
- A terminal decides how a link looks and opens. cards adds no underline
  or color of its own.
- A need for another scheme, such as `mailto`, would be the reason to
  come back to this.
