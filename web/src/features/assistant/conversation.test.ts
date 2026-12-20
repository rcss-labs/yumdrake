import { describe, expect, it } from 'vitest'
import type { AssistantCitation, AssistantConversation, AssistantEvent } from '../../api/types'
import { emptyConversation, reduce, type AssistantTurn, type ConversationAction, type ConversationState } from './conversation'

function run(actions: ConversationAction[], from: ConversationState = emptyConversation): ConversationState {
  return actions.reduce(reduce, from)
}

function turnAt(source: { turns: AssistantTurn[] }, index: number): AssistantTurn {
  const turn = source.turns[index]
  if (!turn) {
    throw new Error(`no turn at ${index}`)
  }
  return turn
}

const event = (e: AssistantEvent): ConversationAction => ({ type: 'event', event: e })
const citation = (n: number, quote: string): AssistantCitation => ({ n, handle: `h${n}`, kind: 'log', quote })

describe('conversation reducer', () => {
  it('ask then text deltas build one assistant turn', () => {
    const state = run([
      { type: 'ask', message: 'why?' },
      event({ type: 'meta', conversation_id: 'c1', provider: 'bedrock', model: 'm' }),
      event({ type: 'text', delta: 'Be' }),
      event({ type: 'text', delta: 'cause' }),
    ])
    expect(state.busy).toBe(true)
    expect(state.conversationId).toBe('c1')
    expect(state.turns).toHaveLength(2)
    expect(turnAt(state, 0)).toMatchObject({ role: 'user', text: 'why?', streaming: false })
    expect(turnAt(state, 1)).toMatchObject({
      role: 'assistant',
      text: 'Because',
      streaming: true,
      meta: { provider: 'bedrock', model: 'm' },
    })
    expect(turnAt(state, 0).key).not.toBe(turnAt(state, 1).key)
  })

  it('tool, cite, card and risk land on the turn', () => {
    const card = { id: 'k1', kind: 'run' as const, params: {}, reason: 'r' }
    const state = run([
      { type: 'ask', message: 'q' },
      event({ type: 'tool', name: 'read_log', args: 'run 1', status: 'denied' }),
      event({ type: 'cite', citation: citation(1, 'boom') }),
      event({ type: 'card', card }),
      event({ type: 'risk', level: 'high', note: 'careful' }),
      event({ type: 'error', code: 'x', message: 'bad', provider: 'p' }),
      event({ type: 'usage', in: 1, out: 2 }),
    ])
    expect(turnAt(state, 1)).toMatchObject({
      tools: [{ name: 'read_log', args: 'run 1', status: 'denied' }],
      citations: [citation(1, 'boom')],
      cards: [card],
      risk: { level: 'high', note: 'careful' },
      error: { code: 'x', message: 'bad', provider: 'p' },
    })
  })

  it('a repeated citation number replaces', () => {
    const state = run([
      { type: 'ask', message: 'q' },
      event({ type: 'cite', citation: citation(1, 'old') }),
      event({ type: 'cite', citation: citation(2, 'two') }),
      event({ type: 'cite', citation: citation(1, 'new') }),
    ])
    expect(turnAt(state, 1).citations.map((c) => [c.n, c.quote])).toEqual([
      [2, 'two'],
      [1, 'new'],
    ])
  })

  it('done ends the turn', () => {
    const state = run([{ type: 'ask', message: 'q' }, event({ type: 'done', reason: 'stop' })])
    expect(state.busy).toBe(false)
    expect(turnAt(state, 1).streaming).toBe(false)
  })

  it('failed puts the message on the turn and ends it', () => {
    const state = run([{ type: 'ask', message: 'q' }, { type: 'failed', error: { code: 'c', message: 'm' } }])
    expect(state.busy).toBe(false)
    expect(turnAt(state, 1)).toMatchObject({ streaming: false, error: { code: 'c', message: 'm' } })
  })

  it('events without a streaming turn are ignored', () => {
    const done = run([{ type: 'ask', message: 'q' }, event({ type: 'done', reason: 'stop' })])
    expect(run([event({ type: 'text', delta: 'late' })], done)).toBe(done)
    expect(run([event({ type: 'text', delta: 'x' })])).toBe(emptyConversation)
  })

  it('loaded maps stored messages', () => {
    const conversation: AssistantConversation = {
      id: 'c9',
      task: 'ask',
      title: 't',
      updated_at: '2026-12-11T10:00:00Z',
      context: { page: 'other' },
      messages: [
        { role: 'user', text: 'hi', tools: [], citations: [], cards: [] },
        {
          role: 'assistant',
          text: 'hello [1]',
          tools: [{ name: 'n', args: 'a', status: 'ok' }],
          citations: [citation(1, 'q')],
          cards: [],
          risk: { level: 'medium', note: 'n' },
        },
      ],
    }
    const state = run([{ type: 'loaded', conversation }])
    expect(state.conversationId).toBe('c9')
    expect(state.busy).toBe(false)
    expect(state.turns.map((t) => [t.role, t.text, t.streaming])).toEqual([
      ['user', 'hi', false],
      ['assistant', 'hello [1]', false],
    ])
    expect(turnAt(state, 1)).toMatchObject({ risk: { level: 'medium', note: 'n' }, citations: [citation(1, 'q')] })
  })

  it('reset empties', () => {
    expect(run([{ type: 'ask', message: 'q' }, { type: 'reset' }])).toEqual(emptyConversation)
  })

  it('meta keeps the request id the answer is rated by', () => {
    const state = run([
      { type: 'ask', message: 'q' },
      event({ type: 'meta', conversation_id: 'c1', provider: 'bedrock', model: 'm', request_id: 'req-7' }),
    ])
    expect(turnAt(state, 1).requestId).toBe('req-7')
  })

  it('usage events add up to the units of the turn', () => {
    const state = run([
      { type: 'ask', message: 'q' },
      event({ type: 'usage', in: 1000, out: 200 }),
      event({ type: 'usage', in: 3000, out: 400 }),
    ])
    expect(turnAt(state, 1).units).toBe(4600)
    expect(turnAt(state, 0).units).toBe(0)
  })

  it('times each step and the whole turn from the moments the events came', () => {
    const state = run([
      { type: 'ask', message: 'q', at: 10_000 },
      { type: 'event', at: 10_200, event: { type: 'tool', name: 'get_run', args: '1', status: 'ok' } },
      { type: 'event', at: 11_600, event: { type: 'tool', name: 'get_run_log', args: '1', status: 'ok' } },
      { type: 'event', at: 22_100, event: { type: 'done', reason: 'stop' } },
    ])
    expect(turnAt(state, 1).tools.map((tool) => tool.ms)).toEqual([200, 1400])
    expect(turnAt(state, 1).seconds).toBe(12)
  })

  it('without moments there are no times', () => {
    const state = run([{ type: 'ask', message: 'q' }, event({ type: 'tool', name: 'n', args: 'a', status: 'ok' }), event({ type: 'done', reason: 'stop' })])
    expect(turnAt(state, 1).tools[0]?.ms).toBeUndefined()
    expect(turnAt(state, 1).seconds).toBeUndefined()
  })

  it('loaded restores the request id, model, units and seconds, and older messages have none', () => {
    const conversation: AssistantConversation = {
      id: 'c9',
      task: 'ask',
      title: 't',
      updated_at: '2026-12-11T10:00:00Z',
      context: { page: 'other' },
      messages: [
        { role: 'user', text: 'old', tools: [], citations: [], cards: [] },
        { role: 'assistant', text: 'old answer', tools: [], citations: [], cards: [] },
        { role: 'user', text: 'new', tools: [], citations: [], cards: [] },
        { role: 'assistant', text: 'new answer', tools: [], citations: [], cards: [], request_id: 'req-9', model: 'sonnet', units: 18420, seconds: 12 },
      ],
    }
    const state = run([{ type: 'loaded', conversation }])
    expect(turnAt(state, 1)).toMatchObject({ units: 0 })
    expect(turnAt(state, 1).requestId).toBeUndefined()
    expect(turnAt(state, 3)).toMatchObject({ requestId: 'req-9', model: 'sonnet', units: 18420, seconds: 12 })
  })
})
