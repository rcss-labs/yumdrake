import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook, waitFor } from '@testing-library/react'
import { http, HttpResponse } from 'msw'
import type { ReactNode } from 'react'
import { describe, expect, it } from 'vitest'
import type { AssistantChatRequest } from '../../api/types'
import { server } from '../../test/server'
import { S } from './strings'
import { assistantKeys } from './queries'
import type { AssistantTurn } from './conversation'
import { useConversation } from './useConversation'

function turnAt(source: { turns: AssistantTurn[] }, index: number): AssistantTurn {
  const turn = source.turns[index]
  if (!turn) {
    throw new Error(`no turn at ${index}`)
  }
  return turn
}

const encoder = new TextEncoder()
const request: AssistantChatRequest = { task: 'ask', message: 'hi', context: { page: 'other' } }

function frame(name: string, data: unknown): string {
  return `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`
}

function sse(body: string | ReadableStream<Uint8Array>) {
  return new HttpResponse(typeof body === 'string' ? encoder.encode(body) : body, {
    headers: { 'Content-Type': 'text/event-stream' },
  })
}

const fullAnswer =
  frame('meta', { conversation_id: 'c1', provider: 'bedrock', model: 'm' }) +
  frame('text', { delta: 'Hello ' }) +
  frame('text', { delta: 'there' }) +
  frame('done', { reason: 'stop' })

function setup() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>
  return { client, ...renderHook(() => useConversation(), { wrapper }) }
}

/** A stream that stays open after one delta, so a turn stays busy until the test ends it. */
function openStream() {
  let controller!: ReadableStreamDefaultController<Uint8Array>
  let signal: AbortSignal | undefined
  const stream = new ReadableStream<Uint8Array>({
    start(c) {
      controller = c
      c.enqueue(encoder.encode(frame('text', { delta: 'partial' })))
    },
  })
  return { stream, controller: () => controller, signal: () => signal, setSignal: (s: AbortSignal) => (signal = s) }
}

describe('useConversation', () => {
  it('a full answer', async () => {
    server.use(http.post('/api/v1/assistant/chat', () => sse(fullAnswer)))
    const { result } = setup()
    act(() => result.current.send(request))
    expect(result.current.busy).toBe(true)
    await waitFor(() => expect(result.current.busy).toBe(false))
    expect(result.current.conversationId).toBe('c1')
    expect(result.current.turns.map((t) => [t.role, t.text, t.streaming])).toEqual([
      ['user', 'hi', false],
      ['assistant', 'Hello there', false],
    ])
    expect(turnAt(result.current, 1).meta).toEqual({ provider: 'bedrock', model: 'm' })
  })

  it('a follow-up sends the conversation id', async () => {
    const bodies: AssistantChatRequest[] = []
    server.use(
      http.post('/api/v1/assistant/chat', async ({ request: incoming }) => {
        bodies.push((await incoming.json()) as AssistantChatRequest)
        return sse(fullAnswer)
      }),
    )
    const { result } = setup()
    act(() => result.current.send(request))
    await waitFor(() => expect(result.current.busy).toBe(false))
    act(() => result.current.send({ ...request, message: 'and then?' }))
    await waitFor(() => expect(bodies).toHaveLength(2))
    expect(bodies[0]?.conversation_id).toBeUndefined()
    expect(bodies[1]?.conversation_id).toBe('c1')
    await waitFor(() => expect(result.current.busy).toBe(false))
  })

  it("budget refusal shows the server's sentence", async () => {
    const message = "You have used today's assistant allowance (400,000 units). It resets at 00:00 on 12 Dec."
    server.use(
      http.post('/api/v1/assistant/chat', () =>
        HttpResponse.json({ error: { code: 'assistant_budget', message } }, { status: 429 }),
      ),
    )
    const { result } = setup()
    act(() => result.current.send(request))
    await waitFor(() => expect(result.current.busy).toBe(false))
    expect(turnAt(result.current, 1).error?.message).toBe(message)
    expect(turnAt(result.current, 1).streaming).toBe(false)
  })

  it('a third turn shows the two-answers sentence', async () => {
    server.use(
      http.post('/api/v1/assistant/chat', () =>
        HttpResponse.json({ error: { code: 'too_many_requests', message: 'server words' } }, { status: 429 }),
      ),
    )
    const { result } = setup()
    act(() => result.current.send(request))
    await waitFor(() => expect(result.current.busy).toBe(false))
    expect(turnAt(result.current, 1).error?.message).toBe(S.tooManyTurns)
  })

  it('a network failure falls back to a sentence for the person', async () => {
    server.use(http.post('/api/v1/assistant/chat', () => HttpResponse.error()))
    const { result } = setup()
    act(() => result.current.send(request))
    await waitFor(() => expect(result.current.busy).toBe(false))
    expect(turnAt(result.current, 1).error?.message).toBeTruthy()
  })

  it('stop keeps the text so far', async () => {
    const open = openStream()
    server.use(
      http.post('/api/v1/assistant/chat', ({ request: incoming }) => {
        open.setSignal(incoming.signal)
        return sse(open.stream)
      }),
    )
    const { result } = setup()
    act(() => result.current.send(request))
    await waitFor(() => expect(turnAt(result.current, 1).text).toBe('partial'))
    act(() => result.current.stop())
    expect(result.current.busy).toBe(false)
    expect(turnAt(result.current, 1)).toMatchObject({ text: 'partial', streaming: false })
    await waitFor(() => expect(open.signal()?.aborted).toBe(true))
    expect(turnAt(result.current, 1).text).toBe('partial')
  })

  it('unmount aborts the request', async () => {
    const open = openStream()
    server.use(
      http.post('/api/v1/assistant/chat', ({ request: incoming }) => {
        open.setSignal(incoming.signal)
        return sse(open.stream)
      }),
    )
    const { result, unmount } = setup()
    act(() => result.current.send(request))
    await waitFor(() => expect(turnAt(result.current, 1).text).toBe('partial'))
    unmount()
    await waitFor(() => expect(open.signal()?.aborted).toBe(true))
  })

  it('send while busy is ignored', async () => {
    const open = openStream()
    let calls = 0
    server.use(
      http.post('/api/v1/assistant/chat', () => {
        calls++
        return sse(open.stream)
      }),
    )
    const { result } = setup()
    act(() => result.current.send(request))
    act(() => result.current.send({ ...request, message: 'second' }))
    await waitFor(() => expect(turnAt(result.current, 1).text).toBe('partial'))
    expect(calls).toBe(1)
    expect(result.current.turns).toHaveLength(2)
    act(() => result.current.stop())
  })

  it('done refreshes the status and the conversations list', async () => {
    server.use(http.post('/api/v1/assistant/chat', () => sse(fullAnswer)))
    const { result, client } = setup()
    client.setQueryData(assistantKeys.status, { day_used: 1 })
    client.setQueryData(assistantKeys.conversations, { conversations: [] })
    act(() => result.current.send(request))
    await waitFor(() => expect(result.current.busy).toBe(false))
    expect(client.getQueryState(assistantKeys.status)?.isInvalidated).toBe(true)
    expect(client.getQueryState(assistantKeys.conversations)?.isInvalidated).toBe(true)
  })

  it('load shows a stored conversation, reset empties it', async () => {
    server.use(
      http.get('/api/v1/assistant/conversations/c7', () =>
        HttpResponse.json({
          id: 'c7',
          task: 'ask',
          title: 't',
          updated_at: '2026-12-11T10:00:00Z',
          context: { page: 'other' },
          messages: [
            { role: 'user', text: 'q', tools: [], citations: [], cards: [] },
            { role: 'assistant', text: 'a', tools: [], citations: [], cards: [] },
          ],
        }),
      ),
    )
    const { result } = setup()
    await act(() => result.current.load('c7'))
    expect(result.current.conversationId).toBe('c7')
    expect(result.current.turns).toHaveLength(2)
    act(() => result.current.reset())
    expect(result.current.turns).toEqual([])
    expect(result.current.conversationId).toBeNull()
  })
})
