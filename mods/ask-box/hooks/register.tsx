import type { Register } from 'claude-code'

import { WORD_MARK, WORD_SEPARATOR, parseAsk, splitLinks } from '../lib/ask'

type Logger = { ui: { log: (text: string, options: { to: 'debug' }) => void } }
type Failed<E, R> = ((e: E) => R) & { event: string; error: { kind: string; message?: string } }

// On a throw, say why in the debug log and let the engine draw the fence as
// a normal code block: the person still reads the ask, unboxed.
const skipOnFailure = <E, R>($: Logger, e: E, next: Failed<E, R>): R => {
  const why = next.error.message === undefined ? next.error.kind : `${next.error.kind}: ${next.error.message}`
  $.ui.log(`ask-box: ${next.event} skipped (${why})`, { to: 'debug' })
  return next(e)
}

// Purple for "this needs you": far from the green, orange, red and blue a
// status table uses for progress, so an ask never reads as a state. The
// status table's `question` rows share it. Carbon's purple 50.
const ASK_PURPLE = '#a56eff'

const ASK = 'ask'

export const register: Register = on => {
  // A ```ask fence in a reply, terminal only. While the fence streams an
  // empty Box holds its source back; once closed the lines draw in a purple
  // box. A `word | effect` line draws the word bold and purple with a mark;
  // any other line draws as plain text and wraps inside the box. A fence
  // with no lines draws as a normal code block.
  on('ui.render', { component: 'CodeBlock', props: { language: ASK } }, async ($, e, next) => {
    const { Box, Link, Text } = $.ui.resolve(e)
    if (!e.props.isClosed) return <Box />

    const lines = parseAsk(e.props.source)
    if (lines.length === 0) return next(e)

    const drawText = (text: string) =>
      splitLinks(text).map(part => (part.href === undefined ? part.text : <Link href={part.href}>{part.text}</Link>))
    const rows = lines.map(line =>
      line.word === null ? (
        <Text>{drawText(line.text)}</Text>
      ) : (
        <Box flexDirection="row">
          <Text color={ASK_PURPLE} bold>{`${WORD_MARK} ${line.word}`}</Text>
          <Text>{WORD_SEPARATOR}</Text>
          <Text>{drawText(line.text)}</Text>
        </Box>
      ),
    )

    return (
      <Box flexDirection="column" alignSelf="flex-start" borderStyle="bold" borderColor={ASK_PURPLE} paddingX={1}>
        {rows}
      </Box>
    )
  }).catch(skipOnFailure)
}
