import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { layoutStatus, levelOf, parseStatus, splitLinks, tallyOf } from '../lib/status.ts'

describe('levelOf', () => {
  test('maps state words to a level, any case', () => {
    assert.equal(levelOf('ok'), 'ok')
    assert.equal(levelOf(' Done '), 'ok')
    assert.equal(levelOf('changed'), 'watch')
    assert.equal(levelOf('WARN'), 'watch')
    assert.equal(levelOf('broken'), 'bad')
    assert.equal(levelOf('err'), 'bad')
    assert.equal(levelOf('todo'), 'todo')
    assert.equal(levelOf('Planned'), 'todo')
    assert.equal(levelOf('later'), 'todo')
    assert.equal(levelOf('Question'), 'question')
    assert.equal(levelOf('ask'), 'question')
    assert.equal(levelOf('parked'), 'parked')
    assert.equal(levelOf('hold'), 'parked')
    assert.equal(levelOf('deferred'), 'parked')
  })

  test('an unknown word has no level', () => {
    assert.equal(levelOf('maybe'), 'none')
    assert.equal(levelOf(''), 'none')
  })
})

describe('parseStatus', () => {
  test('reads rows and the worst level', () => {
    const table = parseStatus('ok | metrics collector | no restarts\nchanged | shard config | new value\n')
    assert.equal(table.header, null)
    assert.deepEqual(
      table.rows.map(r => [r.level, r.cells]),
      [
        ['ok', ['ok', 'metrics collector', 'no restarts']],
        ['watch', ['changed', 'shard config', 'new value']],
      ],
    )
    assert.equal(table.worst, 'watch')
  })

  test('a first row starting with state is the header', () => {
    const table = parseStatus('state | check | note\nbroken | terraform plan | locked')
    assert.deepEqual(table.header, ['state', 'check', 'note'])
    assert.equal(table.rows.length, 1)
    assert.equal(table.worst, 'bad')
  })

  test('accepts a pasted markdown table', () => {
    const table = parseStatus('| State | Check |\n|---|:---:|\n| ok | build |\n| fail | deploy |')
    assert.deepEqual(table.header, ['State', 'Check'])
    assert.deepEqual(
      table.rows.map(r => r.level),
      ['ok', 'bad'],
    )
  })

  test('todo ranks below ok, so planned rows never raise the table', () => {
    assert.equal(parseStatus('todo | a\nplanned | b').worst, 'todo')
    assert.equal(parseStatus('todo | a\nok | b').worst, 'ok')
    assert.equal(parseStatus('todo | a\nmaybe | b').worst, 'todo')
    assert.equal(parseStatus('todo | a\nchanged | b').worst, 'watch')
  })

  test('parked ranks lowest, a question beats watch, broken beats a question', () => {
    assert.equal(parseStatus('parked | a').worst, 'parked')
    assert.equal(parseStatus('parked | a\ntodo | b').worst, 'todo')
    assert.equal(parseStatus('parked | a\nok | b').worst, 'ok')
    assert.equal(parseStatus('changed | a\nquestion | b').worst, 'question')
    assert.equal(parseStatus('question | a\nbroken | b').worst, 'bad')
  })

  test('blank source has no rows', () => {
    assert.equal(parseStatus('\n  \n').rows.length, 0)
    assert.equal(parseStatus('').worst, 'none')
  })
})

describe('cell levels', () => {
  test('a state word and a colon give a cell its level', () => {
    const table = parseStatus('ok | ok: green | Broken: rolled back | plain')
    const row = table.rows[0]
    assert.deepEqual(row.cells, ['ok', 'green', 'rolled back', 'plain'])
    assert.deepEqual(row.cellLevels, ['ok', 'ok', 'bad', 'none'])
  })

  test('an unknown word or no space after the colon stays text', () => {
    const row = parseStatus('ok | note: keep | ok:tight | https://x').rows[0]
    assert.deepEqual(row.cells, ['ok', 'note: keep', 'ok:tight', 'https://x'])
    assert.deepEqual(row.cellLevels, ['ok', 'none', 'none', 'none'])
  })

  test('a cell level counts toward the worst level', () => {
    assert.equal(parseStatus('ok | build | broken: deploy').worst, 'bad')
  })

  test('a marked cell draws with its mark', () => {
    const laid = layoutStatus(parseStatus('ok | todo: docs | x'))
    assert.deepEqual(laid.rows[0].cells, ['✓ ok', '○ docs', 'x'])
    assert.deepEqual(laid.rows[0].cellLevels, ['ok', 'todo', 'none'])
  })
})

describe('layoutStatus', () => {
  test('marks state words and pads all but the last column', () => {
    const laid = layoutStatus(parseStatus('state | check | note\nok | a | fine\nbroken | longer name | x'))
    assert.deepEqual(laid.header, ['state   ', 'check      ', 'note'])
    assert.deepEqual(laid.rows[0].cells, ['✓ ok    ', 'a          ', 'fine'])
    assert.deepEqual(laid.rows[1].cells, ['✗ broken', 'longer name', 'x'])
    assert.equal(laid.width, '✗ broken │ longer name │ fine'.length)
  })

  test('a todo row gets its own mark', () => {
    const laid = layoutStatus(parseStatus('todo | a'))
    assert.deepEqual(laid.rows[0].cells, ['○ todo', 'a'])
  })

  test('question and parked rows get their own marks', () => {
    const laid = layoutStatus(parseStatus('question | Q1\nparked | P1'))
    assert.deepEqual(
      laid.rows.map(r => r.cells[0]),
      ['? question', '‖ parked  '],
    )
  })

  test('short rows are filled to the column count', () => {
    const laid = layoutStatus(parseStatus('ok | a | note\nmaybe'))
    assert.deepEqual(laid.rows[1].cells, ['· maybe', ' ', ''])
  })
})

describe('tallyOf', () => {
  test('counts open questions and parked rows, questions first', () => {
    const table = parseStatus('parked | P1\nquestion | Q1\nok | done\nquestion | Q2')
    assert.deepEqual(tallyOf(table.rows), [
      { level: 'question', text: '? 2 open questions' },
      { level: 'parked', text: '‖ 1 parked' },
    ])
  })

  test('one question reads singular', () => {
    assert.deepEqual(tallyOf(parseStatus('ask | Q1').rows), [{ level: 'question', text: '? 1 open question' }])
  })

  test('a cell prefix counts, and a row counts once', () => {
    const table = parseStatus('ok | build | parked: docs\nquestion | Q1 | question: which color')
    assert.deepEqual(tallyOf(table.rows), [
      { level: 'question', text: '? 1 open question' },
      { level: 'parked', text: '‖ 1 parked' },
    ])
  })

  test('a table with neither has no tally', () => {
    assert.deepEqual(tallyOf(parseStatus('ok | a\ntodo | b\nbroken | c').rows), [])
  })
})

describe('links', () => {
  test('splitLinks cuts a cell into text and named links', () => {
    assert.deepEqual(splitLinks('see [PR #5](https://x/5) now'), [
      { text: 'see ' },
      { text: 'PR #5', href: 'https://x/5' },
      { text: ' now' },
    ])
    assert.deepEqual(splitLinks('plain'), [{ text: 'plain' }])
  })

  test('columns are as wide as the label, not the URL', () => {
    const laid = layoutStatus(parseStatus('state | pr\nok | [#5](https://github.com/o/r/pull/5)\nok | longer'))
    assert.deepEqual(laid.header, ['state', 'pr'])
    assert.equal(laid.width, 'state │ longer'.length)
  })

  test('a link works after a state prefix', () => {
    const row = parseStatus('ok | broken: [deploy](https://x/d)').rows[0]
    assert.deepEqual(row.cellLevels, ['ok', 'bad'])
    assert.equal(row.cells[1], '[deploy](https://x/d)')
  })
})
