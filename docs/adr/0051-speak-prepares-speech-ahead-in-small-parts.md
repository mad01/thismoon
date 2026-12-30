# ADR-0051: speak synthesizes speech ahead of playback in small parts and retries a stalled remote attempt

**Date:** 2026-09-23
**Status:** Accepted

**Scope:** `services/speak`: `internal/chunk`, `internal/audiocache`,
`internal/playback`, `internal/ttsclient`, `internal/gemini` and the
document routes in `internal/web/docs.go`. Recorded from the code on
2026-12-06; the decision is older.

## Context

speak can synthesize through a remote text-to-speech (TTS) provider as
well as the local engine. Remote speech models do not stream. They answer
with the whole clip at once, so the time to the first sound is the whole
synthesis. Gemini 3.1 Flash TTS through OpenRouter took 3.2 seconds for a
7-word sentence and 21.6 seconds for 120 words.

Before this decision speak asked for one sentence at a time on play. That
meant a wait on every press, and a gap whenever a short sentence ended
before the next, longer one arrived. Some requests also ran past what was
then a 30-second client timeout.

A remote model reads better with a few sentences of context than with one.
Healthy parts of up to about 700 characters took 15 to 22 seconds, with
tails near 45. A request also stalls now and then, at random. The first
version of this design gave a remote request 2 minutes. A part then failed
in production with "did not answer within 2m0s", and the same
323-character text took 14.0, 15.2, 15.7 and 44.8 seconds in four tries.

The local engine takes a second or two per part and does not stall at
random. A hung one would only hang again.

Apart from the one-sentence-on-play behaviour it replaced, the
alternatives were not recorded.

## Decision

- **Ahead of playback.** speak serve synthesizes a registered document's
  parts into a disk cache and plays them from there. Synthesis starts when
  the page plays a part or asks to prepare the document, never on
  registration: a page registers on every view, and a remote provider
  bills every part. A part played before it is ready jumps the queue.
- **Small parts.** A part holds at most 600 characters (`chunk.MaxChars`),
  so one part answers well inside the remote timeout. Live playback, which
  synthesizes while it plays, starts with a one-sentence part so the first
  sound comes after one short request, then grows to 250 and 600
  characters (`chunk.Live`). A prepared section starts with a part of at
  most 250 characters (`chunk.Prepared`), so a section played before it is
  ready still starts soon.
- **Run ahead.** Model Context Protocol (MCP) playback keeps 2 parts
  synthesizing ahead of the one playing. With one ahead, a short part that
  plays out before a long one arrives leaves a gap.
- **A bounded attempt and one quick retry.** One attempt at a remote
  provider gets 90 seconds, about twice the slow tail. An attempt that
  times out or answers 5xx is retried once after 500 milliseconds, rather
  than waiting a stall out. The retry runs only when the caller's deadline
  has room for the pause plus a whole attempt. The local engine gets 30
  seconds and no retry.
- **Background retries.** In serve's background queue a part that fails
  upstream gets up to 3 attempts, 15 then 45 seconds apart. A remote model
  stalls now and then on a text it reads fine the next time, so one
  failure is not the text's fault.
- **A stalling provider halts the queue.** A part whose last attempt timed
  out halts the background queue, as an auth or quota failure does. Each
  queued part would otherwise spend its 3 attempts on stalls the same way.
- **A backstop above the clients.** A background synthesis gets 4 minutes.
  A remote client's two attempts of 90 seconds end first; the backstop only
  stops a synthesis that never returns from holding a worker.

## Consequences

- A prepared page plays from the cache: a 4-part document took 18 seconds
  to prepare, then each part came back in about a millisecond.
- A part on a stalling provider can take two 90-second attempts before the
  client gives up. A 10-second probe (doctor, `/enginez`) has no room for a
  retry, so it never retries.
- None of these limits is configurable.
- `src/sentences.ts` in [moon-webkit](https://github.com/mad01/moon-webkit)
  mirrors the ramps in `internal/chunk` for the browser player. A change to
  one needs the same change in the other.
- The numbers were measured on Gemini 3.1 Flash TTS (preview) through
  OpenRouter. What would make the decision worth revisiting was not
  recorded.
