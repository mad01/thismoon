// The CodeBlock hook against the engine's test kit:
// `claude plugin test mods/status-table`.
import { expect, test } from 'claude-code/testing'

const BLOCK = {
  plugin: 'status-table',
  surface: 'terminal',
  component: 'CodeBlock',
} as const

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
