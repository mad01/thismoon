// The CodeBlock hook against the engine's test kit:
// `claude plugin test mods/ask-box`.
import { expect, test } from 'claude-code/testing'

const BLOCK = {
  plugin: 'ask-box',
  surface: 'terminal',
  component: 'CodeBlock',
} as const

const PURPLE = '#a56eff'

test('a closed ask fence draws a purple box with a thick edge', async $ => {
  const source = 'go | build it in a worktree\n'
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'ask', source, isClosed: true } })

  const box = await ui.find({ type: 'Box' })
  expect(box?.props.borderStyle).toBe('bold')
  expect(box?.props.borderColor).toBe(PURPLE)
  await ui.unmount()
})

test('a go-ahead word draws bold and purple, its effect plain', async $ => {
  const source = 'go | build it in a worktree\n'
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'ask', source, isClosed: true } })

  const texts = await ui.findAll({ type: 'Text' })
  expect(texts.map(t => t.props.color)).toEqual([PURPLE, undefined, undefined])
  expect(texts[0]?.props.bold).toBe(true)
  await ui.unmount()
})

test('a plain question draws as one uncolored line', async $ => {
  const source = 'Which store should hold the notes?\n'
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'ask', source, isClosed: true } })

  const texts = await ui.findAll({ type: 'Text' })
  expect(texts.map(t => t.props.color)).toEqual([undefined])
  await ui.unmount()
})

test('an open fence holds its source back with an empty box', async $ => {
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'ask', source: '', isClosed: false } })

  expect(await ui.find({ type: 'Text' })).toBeUndefined()
  await ui.unmount()
})

test('a fence with no lines draws as the engine draws it', async $ => {
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'ask', source: '\n', isClosed: true } })

  expect(await ui.find({ type: 'Box', props: { borderStyle: 'bold' } })).toBeUndefined()
  await ui.unmount()
})

test('a named link draws as a Link with its label', async $ => {
  const source = 'mash | merge [PR #5](https://github.com/o/r/pull/5)\n'
  const ui = await $.ui.mount({ ...BLOCK, props: { language: 'ask', source, isClosed: true } })

  const link = await ui.find({ type: 'Link' })
  expect(link?.props.href).toBe('https://github.com/o/r/pull/5')
  await ui.unmount()
})
