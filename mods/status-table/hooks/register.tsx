import type { Register } from 'claude-code'

import { COLUMN_SEPARATOR, TALLY_SEPARATOR, layoutStatus, parseStatus, splitLinks, tallyOf } from '../lib/status'
import type { Level } from '../lib/status'

type Logger = { ui: { log: (text: string, options: { to: 'debug' }) => void } }
type Failed<E, R> = ((e: E) => R) & { event: string; error: { kind: string; message?: string } }

// On a throw, say why in the debug log and let the engine draw the fence as
// a normal code block: the person still reads the rows, uncolored.
const skipOnFailure = <E, R>($: Logger, e: E, next: Failed<E, R>): R => {
  const why = next.error.message === undefined ? next.error.kind : `${next.error.kind}: ${next.error.message}`
  $.ui.log(`status-table: ${next.event} skipped (${why})`, { to: 'debug' })
  return next(e)
}

// Orange for "keep an eye on": the theme's own `warning` is amber in most
// themes, too close to green for some readers. Carbon's status orange.
const WATCH_ORANGE = '#ff832b'

// Blue for planned work that is not built yet: calm, and far from both
// red and orange. Carbon's blue 50.
const TODO_BLUE = '#4589ff'

// Purple for an open question: the ask-box purple, so purple always means
// "this needs your answer". Carbon's purple 50.
const QUESTION_PURPLE = '#a56eff'

// Gray for work set aside on purpose: present but quiet. Carbon's gray 50.
const PARKED_GRAY = '#8d8d8d'

const COLORS: Record<Level, string | undefined> = {
  parked: PARKED_GRAY,
  todo: TODO_BLUE,
  ok: 'success',
  watch: WATCH_ORANGE,
  question: QUESTION_PURPLE,
  bad: 'error',
  none: undefined,
}

const STATUS = 'status'
const STATUS_LINES = 'status-lines'

const BORDER_COLORS: Record<Level, string> = { ...COLORS, none: 'subtle' } as Record<Level, string>

export const register: Register = on => {
  // A ```status fence in a reply, terminal only. While the fence streams an
  // empty Box holds its source back; once closed the rows draw in a box as
  // wide as its rows, whose edge takes the worst row's color. A
  // ```status-lines fence also draws a dim line between rows (the engine
  // passes only the info string's first word, so it is a second name). A
  // fence with no rows draws as a normal code block. A table with open
  // questions or parked rows ends with a line that counts them.
  on('ui.render', { component: 'CodeBlock', props: { language: [STATUS, STATUS_LINES] } }, async ($, e, next) => {
    const { Box, Link, Text } = $.ui.resolve(e)
    if (!e.props.isClosed) return <Box />

    const table = parseStatus(e.props.source)
    if (table.rows.length === 0) return next(e)

    const laid = layoutStatus(table)
    const rule = <Text dimColor>{'─'.repeat(laid.width)}</Text>
    const header =
      laid.header === null
        ? []
        : [
            <Text bold>{laid.header.join(COLUMN_SEPARATOR)}</Text>,
            rule,
          ]
    // One Text per cell, so a cell with a state prefix takes its own color;
    // a `[label](url)` inside it draws as a clickable Link.
    const drawCell = (cell: string) =>
      splitLinks(cell).map(part => (part.href === undefined ? part.text : <Link href={part.href}>{part.text}</Link>))
    const rows = laid.rows.map(row => (
      <Box flexDirection="row">
        {row.cells.flatMap((cell, i) => {
          const level = row.cellLevels[i] ?? 'none'
          const text = (
            <Text color={COLORS[level]} bold={level !== 'none'}>
              {drawCell(cell)}
            </Text>
          )
          return i === 0 ? [text] : [<Text>{COLUMN_SEPARATOR}</Text>, text]
        })}
      </Box>
    ))
    const lined = e.props.language === STATUS_LINES
    const body = lined ? rows.flatMap((row, i) => (i === 0 ? [row] : [rule, row])) : rows
    const tally = tallyOf(table.rows)
    const footer =
      tally.length === 0
        ? []
        : [
            rule,
            <Box flexDirection="row">
              {tally.flatMap((part, i) => {
                const text = (
                  <Text color={COLORS[part.level]} bold>
                    {part.text}
                  </Text>
                )
                return i === 0 ? [text] : [<Text>{TALLY_SEPARATOR}</Text>, text]
              })}
            </Box>,
          ]

    return (
      <Box flexDirection="column" alignSelf="flex-start" borderStyle="bold" borderColor={BORDER_COLORS[table.worst]} paddingX={1}>
        {[...header, ...body, ...footer]}
      </Box>
    )
  }).catch(skipOnFailure)
}
