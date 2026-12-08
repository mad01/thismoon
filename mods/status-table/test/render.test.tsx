// The CodeBlock hook against the engine's test kit:
// `claude plugin test mods/status-table`.
import { expect, test } from 'claude-code/testing'

const BLOCK = {
  plugin: 'status-table',
  surface: 'terminal',
  component: 'CodeBlock',
} as const

// The kit's props filter also matches a Text without the prop, so count here.
type Mounted = { findAll: (q: { type: string }) => Promise<{ props: { dimColor?: boolean; color?: string } }[]> }
const dimLines = async (ui: Mounted): Promise<number> =>
  (await ui.findAll({ type: 'Text' })).filter(t => t.props.dimColor === true).length

const SOURCE = 'state | check | note\nok | build | green\nbroken | deploy | rolled back\n'

test('a closed status fence draws a box edged in the worst color', async $ => {
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'status', source: SOURCE, isClosed: true } })

  const box = await ui.find({ type: 'Box' })
  expect(box?.props.borderStyle).toBe('bold')
  expect(box?.props.borderColor).toBe('error')
  await ui.unmount()
})

test('an open fence holds its source back with an empty box', async $ => {
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'status', source: '', isClosed: false } })

  expect(await ui.find({ type: 'Text' })).toBeUndefined()
  await ui.unmount()
})

test('a fence with no rows draws as the engine draws it', async $ => {
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'status', source: '\n', isClosed: true } })

  expect(await ui.find({ type: 'Box', props: { borderStyle: 'bold' } })).toBeUndefined()
  await ui.unmount()
})

test('a table of done and planned rows is edged green', async $ => {
  const source = 'state | step\nok | build\ntodo | docs\n'
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'status', source, isClosed: true } })

  const box = await ui.find({ type: 'Box' })
  expect(box?.props.borderColor).toBe('success')
  await ui.unmount()
})

test('a status fence has a dim line under the header only', async $ => {
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'status', source: SOURCE, isClosed: true } })

  expect(await dimLines(ui)).toBe(1)
  await ui.unmount()
})

test('a status-lines fence also has a dim line between rows', async $ => {
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'status-lines', source: SOURCE, isClosed: true } })

  expect(await dimLines(ui)).toBe(2)
  await ui.unmount()
})

test('a single row has no line under it', async $ => {
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'status-lines', source: 'ok | build\n', isClosed: true } })

  expect(await dimLines(ui)).toBe(0)
  await ui.unmount()
})

test('a cell with a state prefix draws in its own color', async $ => {
  const source = 'ok | build | broken: deploy\n'
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'status', source, isClosed: true } })

  const colors = (await ui.findAll({ type: 'Text' })).map(t => t.props.color)
  expect(colors).toEqual(['success', undefined, undefined, undefined, 'error'])
  await ui.unmount()
})

test('a named link in a cell draws as a Link with its label', async $ => {
  const source = 'ok | [PR #5](https://github.com/o/r/pull/5)\n'
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'status', source, isClosed: true } })

  const link = await ui.find({ type: 'Link' })
  expect(link?.props.href).toBe('https://github.com/o/r/pull/5')
  await ui.unmount()
})

test('an open question edges the table purple and adds a count line', async $ => {
  const source = 'state | id | item\nchanged | 1 | config\nquestion | Q1 | which color\nparked | P1 | auto-number\n'
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'status', source, isClosed: true } })

  const box = await ui.find({ type: 'Box' })
  expect(box?.props.borderColor).toBe('#a56eff')
  const texts = await ui.findAll({ type: 'Text' })
  const tally = texts.filter(t => t.props.color !== undefined).slice(-2)
  expect(tally.map(t => t.props.color)).toEqual(['#a56eff', '#8d8d8d'])
  expect(await dimLines(ui)).toBe(2)
  await ui.unmount()
})

test('a broken row keeps the edge red beside an open question', async $ => {
  const source = 'question | Q1\nbroken | deploy\n'
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'status', source, isClosed: true } })

  const box = await ui.find({ type: 'Box' })
  expect(box?.props.borderColor).toBe('error')
  await ui.unmount()
})

test('a table of parked rows only is edged gray', async $ => {
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'status', source: 'parked | P1\n', isClosed: true } })

  const box = await ui.find({ type: 'Box' })
  expect(box?.props.borderColor).toBe('#8d8d8d')
  await ui.unmount()
})
