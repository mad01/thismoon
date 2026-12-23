// The status line switch against the engine's own test kit: `claude plugin
// test mods/panel-policy`. The hooks registered here stand beneath the plugin
// for the engine: the clock, the pinned lines, the toasts and the spawn.
import { expect, mock, test } from 'claude-code/testing'
import type { MockClock } from 'claude-code/testing'
import type { AgentSpawnInput, On } from 'claude-code'

type World = {
  statuses: Array<string | undefined>
  toasts: string[]
  // The model each spawn reached the engine with.
  models: Array<string | undefined>
  clock: MockClock
}

function seat(on: On): World {
  const world: World = { statuses: [], toasts: [], models: [], clock: mock.clock(on) }
  on('ui.status', (_$, e) => {
    world.statuses.push(e.text)
    return { value: undefined }
  })
  on('ui.toast', (_$, e) => {
    world.toasts.push(e.text)
    return { value: undefined }
  })
  on('ui.log', () => ({ value: undefined }))
  on('session.start', (_$, e) => ({ cwd: e.cwd }))
  on('agent.spawn', (_$, e) => {
    world.models.push(e.model)
    return { model: 'claude-opus-5-5', agentId: 'a1' }
  })
  on('turn.complete', () => ({ text: '' }))
  return world
}

const start = { cwd: '/repo', surface: null, isInteractive: true } as const

const review: AgentSpawnInput = {
  tool_use_id: 'tu1',
  prompt: 'Review the diff',
  description: 'review the diff',
  subagentType: 'general-purpose',
  provider: { plugin: 'engine', tier: 'core' },
  parentModel: 'claude-opus-5-5',
  background: true,
  fork: false,
}

const returned = { answer: '', durationMs: 1, isAborted: false, turnId: 't1', reason: 'answer', agentId: 'a1' } as const

const PAST_LINGER_MS = 61_000

test('by default the line follows the batch and clears after the linger', { options: { fanoutToast: 1 } }, async ($, on) => {
  const world = seat(on)
  await $.session.start(start)
  await $.agent.spawn(review)
  expect(world.statuses.at(-1)).toBe('0/1 returned · reviewers on opus')
  await $.turn.complete(returned)
  expect(world.statuses.at(-1)).toBe('1/1 returned · reviewers on opus')
  await world.clock.advance(PAST_LINGER_MS)
  expect(world.statuses.at(-1)).toBeUndefined()
})

test('status off: nothing is pinned, and the model rule and the toast stay', { options: { status: false, fanoutToast: 1 } }, async ($, on) => {
  const world = seat(on)
  await $.session.start(start)
  await $.agent.spawn(review)
  await $.turn.complete(returned)
  await world.clock.advance(PAST_LINGER_MS)
  expect(world.statuses).toEqual([])
  expect(world.models).toEqual(['opus'])
  expect(world.toasts).toEqual(['1 agents spawned this turn'])
})
