import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { parseAsk, splitLinks } from '../lib/ask.ts'

describe('parseAsk', () => {
  test('a word, a pipe and an effect is a go-ahead', () => {
    assert.deepEqual(parseAsk('go | build it in a worktree\n'), [{ word: 'go', text: 'build it in a worktree' }])
  })

  test('a line without a pipe is plain text', () => {
    assert.deepEqual(parseAsk('Which store should hold the notes?\n'), [
      { word: null, text: 'Which store should hold the notes?' },
    ])
  })

  test('more than one word before the pipe stays plain', () => {
    assert.deepEqual(parseAsk('Pick one: a | b'), [{ word: null, text: 'Pick one: a | b' }])
  })

  test('a word with nothing after the pipe stays plain', () => {
    assert.deepEqual(parseAsk('go |'), [{ word: null, text: 'go |' }])
  })

  test('empty lines are dropped and the rest keep their order', () => {
    assert.deepEqual(parseAsk('\nship | commit, push and open the pull request\n\nOr say what to change.\n'), [
      { word: 'ship', text: 'commit, push and open the pull request' },
      { word: null, text: 'Or say what to change.' },
    ])
  })

  test('a source of blank lines has no lines', () => {
    assert.deepEqual(parseAsk('\n  \n'), [])
  })
})

describe('splitLinks', () => {
  test('cuts a named link out of the text around it', () => {
    assert.deepEqual(splitLinks('merge [#12](https://github.com/o/r/pull/12) now'), [
      { text: 'merge ' },
      { text: '#12', href: 'https://github.com/o/r/pull/12' },
      { text: ' now' },
    ])
  })

  test('text without a link is one segment', () => {
    assert.deepEqual(splitLinks('plain'), [{ text: 'plain' }])
  })
})
