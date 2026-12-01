// Parses a ```ask fenced block into lines. Pure: no `$`, no harness API.
//
// A line shaped `word | effect` is a go-ahead: one word the person types
// back, then what typing it starts. Any other line is plain text: an open
// question or a request for feedback. Empty lines are dropped.
// A markdown link `[label](url)` in a line draws as its label, clickable.

// word is null on a plain line.
export type AskLine = { word: string | null; text: string }

// The mark drawn before a go-ahead word, so it reads without color.
export const WORD_MARK = '▶'

export const WORD_SEPARATOR = ' │ '

// One word of letters, digits or dashes before the first pipe. A longer
// left side means the pipe is part of a sentence, so the line stays plain.
const GO_AHEAD = /^([A-Za-z][A-Za-z0-9-]*)\s*\|\s*(\S.*)$/

function parseLine(line: string): AskLine {
  const match = GO_AHEAD.exec(line)
  return match === null ? { word: null, text: line } : { word: match[1] ?? '', text: match[2] ?? '' }
}

export function parseAsk(source: string): AskLine[] {
  return source
    .split('\n')
    .map(line => line.trim())
    .filter(line => line !== '')
    .map(parseLine)
}

export type Segment = { text: string; href?: string }

const LINK = /\[([^\]]+)\]\(([^)\s]+)\)/g

// Cuts a line into plain text and named links, in order.
export function splitLinks(text: string): Segment[] {
  const segments: Segment[] = []
  let at = 0
  for (const match of text.matchAll(LINK)) {
    if (match.index > at) segments.push({ text: text.slice(at, match.index) })
    segments.push({ text: match[1] ?? '', href: match[2] ?? '' })
    at = match.index + match[0].length
  }
  if (at < text.length || segments.length === 0) segments.push({ text: text.slice(at) })
  return segments
}
