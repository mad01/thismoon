// Parses a ```status fenced block into rows with a status level, and lays
// the rows out as padded columns. Pure: no `$`, no harness API.
//
// A row is `state | name | note ...`, one per line. The first cell is the
// state word; the rest are free text. A first row whose state cell reads
// `state` is the header. Markdown-style outer pipes and `---|---` separator
// lines are accepted and dropped, so a markdown table pasted in still reads.
//
// Any other cell may start with a state word and a colon (`broken: deploy`):
// the cell takes that level, and the prefix is dropped from its text.
// A markdown link `[label](url)` in any cell draws as its label, clickable.

export type Level = 'parked' | 'todo' | 'ok' | 'watch' | 'question' | 'bad' | 'none'

// cellLevels[0] is the row's level; a cell without a state prefix is `none`.
export type StatusRow = { level: Level; cells: string[]; cellLevels: Level[] }

export type StatusTable = {
  header: string[] | null
  rows: StatusRow[]
  worst: Level
}

const LEVEL_WORDS: Record<Exclude<Level, 'none'>, readonly string[]> = {
  parked: ['parked', 'hold', 'deferred'],
  todo: ['todo', 'planned', 'later'],
  ok: ['ok', 'good', 'pass', 'passed', 'done', 'green', 'healthy', 'up', 'ready'],
  watch: ['watch', 'changed', 'change', 'warn', 'warning', 'pending', 'check', 'orange', 'degraded', 'slow', 'wip'],
  question: ['question', 'ask'],
  bad: ['bad', 'broken', 'err', 'error', 'fail', 'failed', 'failing', 'down', 'blocked', 'red', 'critical'],
}

const LEVELS = Object.keys(LEVEL_WORDS) as Exclude<Level, 'none'>[]

// The mark drawn before the state word, so the level reads without color.
export const MARKS: Record<Level, string> = {
  parked: '‖',
  todo: '○',
  ok: '✓',
  watch: '!',
  question: '?',
  bad: '✗',
  none: '·',
}

// parked and todo rank below ok: set-aside and planned work is no news, so
// a table of done, planned and parked rows reads as fine. question ranks
// above watch, so an open question colors the edge; only bad beats it.
const SEVERITY: Record<Level, number> = { none: 0, parked: 1, todo: 2, ok: 3, watch: 4, question: 5, bad: 6 }

export const COLUMN_SEPARATOR = ' │ '

export function levelOf(word: string): Level {
  const key = word.trim().toLowerCase()
  return LEVELS.find(level => LEVEL_WORDS[level].includes(key)) ?? 'none'
}

function splitCells(line: string): string[] {
  let body = line.trim()
  if (body.startsWith('|')) body = body.slice(1)
  if (body.endsWith('|')) body = body.slice(0, -1)
  return body.split('|').map(cell => cell.trim())
}

const CELL_PREFIX = /^([A-Za-z]+):\s+(.*)$/

function splitCellLevel(cell: string): { level: Level; text: string } {
  const match = CELL_PREFIX.exec(cell)
  const level = match === null ? 'none' : levelOf(match[1] ?? '')
  return level === 'none' ? { level, text: cell } : { level, text: match?.[2] ?? '' }
}

function parseRow(cells: string[]): StatusRow {
  const level = levelOf(cells[0] ?? '')
  const rest = cells.slice(1).map(splitCellLevel)
  return {
    level,
    cells: [cells[0] ?? '', ...rest.map(c => c.text)],
    cellLevels: [level, ...rest.map(c => c.level)],
  }
}

function isSeparatorLine(line: string): boolean {
  return /^\|?\s*:?-{3,}:?\s*(\|\s*:?-{3,}:?\s*)*\|?$/.test(line.trim())
}

export function parseStatus(source: string): StatusTable {
  let header: string[] | null = null
  const rows: StatusRow[] = []
  for (const line of source.split('\n')) {
    if (line.trim() === '' || isSeparatorLine(line)) continue
    const cells = splitCells(line)
    if (header === null && rows.length === 0 && (cells[0] ?? '').toLowerCase() === 'state') {
      header = cells
      continue
    }
    rows.push(parseRow(cells))
  }
  return { header, rows, worst: worstLevel(rows) }
}

export function worstLevel(rows: readonly StatusRow[]): Level {
  let worst: Level = 'none'
  for (const level of rows.flatMap(row => row.cellLevels)) {
    if (SEVERITY[level] > SEVERITY[worst]) worst = level
  }
  return worst
}

// The line under a table that has open questions or parked rows, such as
// `? 2 open questions · ‖ 1 parked`: one part per level, in that order. A
// row counts once, whether the state word or a cell prefix gave the level.
export type TallyPart = { level: 'question' | 'parked'; text: string }

export function tallyOf(rows: readonly StatusRow[]): TallyPart[] {
  const count = (level: Level) => rows.filter(row => row.cellLevels.includes(level)).length
  const questions = count('question')
  const parked = count('parked')
  const parts: TallyPart[] = []
  if (questions > 0) {
    const noun = questions === 1 ? 'open question' : 'open questions'
    parts.push({ level: 'question', text: `${MARKS.question} ${questions} ${noun}` })
  }
  if (parked > 0) parts.push({ level: 'parked', text: `${MARKS.parked} ${parked} parked` })
  return parts
}

export const TALLY_SEPARATOR = ' · '

export type Segment = { text: string; href?: string }

const LINK = /\[([^\]]+)\]\(([^)\s]+)\)/g

// Cuts a cell into plain text and named links, in order.
export function splitLinks(cell: string): Segment[] {
  const segments: Segment[] = []
  let at = 0
  for (const match of cell.matchAll(LINK)) {
    if (match.index > at) segments.push({ text: cell.slice(at, match.index) })
    segments.push({ text: match[1] ?? '', href: match[2] ?? '' })
    at = match.index + match[0].length
  }
  if (at < cell.length || segments.length === 0) segments.push({ text: cell.slice(at) })
  return segments
}

// Character width as the terminal counts it for the text these tables hold:
// one cell per code point, a link counted by its label. Wide glyphs (CJK,
// emoji) would need more.
function widthOf(text: string): number {
  return [...text.replace(LINK, '$1')].length
}

function padTo(text: string, width: number): string {
  return text + ' '.repeat(Math.max(0, width - widthOf(text)))
}

export type LaidOutTable = {
  header: string[] | null
  rows: StatusRow[]
  // The widest line once the cells are joined with COLUMN_SEPARATOR.
  width: number
}

// Puts the mark before each state word and pads every column but the last
// to its widest cell, so one Text per cell lines up under the header.
export function layoutStatus(table: StatusTable): LaidOutTable {
  const marked = table.rows.map(row => ({
    level: row.level,
    cellLevels: row.cellLevels,
    cells: row.cells.map((cell, i) => {
      const level = row.cellLevels[i] ?? 'none'
      return i === 0 || level !== 'none' ? `${MARKS[level]} ${cell}` : cell
    }),
  }))
  const all = table.header === null ? marked.map(r => r.cells) : [table.header, ...marked.map(r => r.cells)]
  const columns = Math.max(...all.map(cells => cells.length))
  const widths = Array.from({ length: columns }, (_, i) => Math.max(...all.map(cells => widthOf(cells[i] ?? ''))))
  const pad = (cells: string[]): string[] =>
    Array.from({ length: columns }, (_, i) => (i === columns - 1 ? (cells[i] ?? '') : padTo(cells[i] ?? '', widths[i] ?? 0)))
  const header = table.header === null ? null : pad(table.header)
  const rows = marked.map(row => ({ ...row, cells: pad(row.cells) }))
  const lines = header === null ? rows.map(r => r.cells) : [header, ...rows.map(r => r.cells)]
  const width = Math.max(...lines.map(cells => widthOf(cells.join(COLUMN_SEPARATOR))))
  return { header, rows, width }
}
