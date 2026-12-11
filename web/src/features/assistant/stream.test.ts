import { http, HttpResponse } from 'msw'
import { describe, expect, it, vi } from 'vitest'
import type { AssistantChatRequest, AssistantEvent } from '../../api/types'
import { server } from '../../test/server'
import { S } from './strings'
import { AssistantRequestError, createSSEParser, streamChat } from './stream'

const request: AssistantChatRequest = { task: 'ask', message: 'hi', context: { page: 'other' } }
const encoder = new TextEncoder()

function frame(name: string, data: unknown): string {
  return `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`
}

function sseResponse(body: ReadableStream<Uint8Array> | string) {
  return new HttpResponse(typeof body === 'string' ? encoder.encode(body) : body, {
    headers: { 'Content-Type': 'text/event-stream' },
  })
}

function parseAll(text: string): AssistantEvent[] {
  const events: AssistantEvent[] = []
  const parser = createSSEParser((event) => events.push(event))
  parser.push(text)
  parser.end()
  return events
}

async function run(): Promise<AssistantEvent[]> {
  const events: AssistantEvent[] = []
  await streamChat(request, { signal: new AbortController().signal, onEvent: (event) => events.push(event) })
  return events
}

describe('wire frames as the Go service and relay emit them', () => {
  // Byte-for-byte what json.Marshal of wire.Cite / wire.Card / wire.Risk / wire.Usage / wire.ToolLine writes (payload at the top level).
  const wire =
    'event: tool\ndata: {"name":"get_run","args":"{\\"run_id\\":42}","status":"ok"}\n\n' +
    'event: cite\ndata: {"n":1,"handle":"run:42:leg:1:seq:3","kind":"log","quote":"boom","run_id":42,"leg_id":1,"seq":3}\n\n' +
    'event: card\ndata: {"id":"k1","kind":"run","run_id":42,"params":{"environment":"env-a"},"reason":"retry it"}\n\n' +
    'event: risk\ndata: {"level":"high","note":"touches prod"}\n\n' +
    'event: usage\ndata: {"in":10,"out":5}\n\n' +
    'event: error\ndata: {"code":"provider_failed","message":"nope"}\n\n' +
    'event: done\ndata: {"reason":"error"}\n\n'

  it('nests the cite and card payloads and keeps the other events flat', () => {
    expect(parseAll(wire)).toEqual([
      { type: 'tool', name: 'get_run', args: '{"run_id":42}', status: 'ok' },
      { type: 'cite', citation: { n: 1, handle: 'run:42:leg:1:seq:3', kind: 'log', quote: 'boom', run_id: 42, leg_id: 1, seq: 3 } },
      { type: 'card', card: { id: 'k1', kind: 'run', run_id: 42, params: { environment: 'env-a' }, reason: 'retry it' } },
      { type: 'risk', level: 'high', note: 'touches prod' },
      { type: 'usage', in: 10, out: 5 },
      { type: 'error', code: 'provider_failed', message: 'nope' },
      { type: 'done', reason: 'error' },
    ])
  })
})

describe('createSSEParser', () => {
  const fixture =
    frame('meta', { conversation_id: 'c1', provider: 'bedrock', model: 'm' }) +
    ': keep-alive\n\n' +
    frame('text', { delta: 'héllo ✓ 日本' }) +
    'event: text\ndata: {"delta":\ndata: "two lines"}\n\n' +
    frame('done', { reason: 'stop' })
  const expected: AssistantEvent[] = [
    { type: 'meta', conversation_id: 'c1', provider: 'bedrock', model: 'm' },
    { type: 'text', delta: 'héllo ✓ 日本' },
    { type: 'text', delta: 'two lines' },
    { type: 'done', reason: 'stop' },
  ]

  it('parses frames at every chunk boundary', () => {
    expect(parseAll(fixture)).toEqual(expected)
    for (let offset = 1; offset < fixture.length; offset++) {
      const events: AssistantEvent[] = []
      const parser = createSSEParser((event) => events.push(event))
      parser.push(fixture.slice(0, offset))
      parser.push(fixture.slice(offset))
      parser.end()
      expect(events, `split at ${offset}`).toEqual(expected)
    }
  })

  it('ignores keep-alive comments', () => {
    expect(parseAll(': ping\n\n' + frame('done', { reason: 'stop' }))).toEqual([{ type: 'done', reason: 'stop' }])
  })

  it('drops unknown events and bad JSON', () => {
    const text = frame('mystery', { a: 1 }) + 'event: text\ndata: {not json\n\n' + frame('text', { delta: 'ok' })
    expect(parseAll(text)).toEqual([{ type: 'text', delta: 'ok' }])
  })

  it('accepts CRLF', () => {
    const text = 'event: text\r\ndata: {"delta":"a"}\r\n\r\nevent: done\r\ndata: {"reason":"stop"}\r\n\r\n'
    expect(parseAll(text)).toEqual([
      { type: 'text', delta: 'a' },
      { type: 'done', reason: 'stop' },
    ])
  })
})

describe('streamChat', () => {
  it.each([
    [429, 'assistant_budget'],
    [403, 'data_policy'],
    [503, 'assistant_unavailable'],
  ])('rejects with the error code on %i', async (status, code) => {
    server.use(http.post('/api/v1/assistant/chat', () => HttpResponse.json({ error: { code, message: 'nope' } }, { status })))
    const error = await run().catch((caught: unknown) => caught)
    expect(error).toBeInstanceOf(AssistantRequestError)
    expect(error).toMatchObject({ status, code, message: 'nope' })
  })

  it('sends the request as JSON with credentials and reads events', async () => {
    let body: unknown
    server.use(
      http.post('/api/v1/assistant/chat', async ({ request: incoming }) => {
        body = await incoming.json()
        return sseResponse(frame('text', { delta: 'a' }) + frame('done', { reason: 'stop' }))
      }),
    )
    expect(await run()).toEqual([
      { type: 'text', delta: 'a' },
      { type: 'done', reason: 'stop' },
    ])
    expect(body).toEqual(request)
  })

  it('emits stream_lost when the body ends without done', async () => {
    server.use(http.post('/api/v1/assistant/chat', () => sseResponse(frame('text', { delta: 'a' }))))
    expect(await run()).toEqual([
      { type: 'text', delta: 'a' },
      { type: 'error', code: 'stream_lost', message: S.streamLost },
      { type: 'done', reason: 'error' },
    ])
  })

  it('aborts the request when the panel closes', async () => {
    let serverSignal: AbortSignal | undefined
    let controller!: ReadableStreamDefaultController<Uint8Array>
    server.use(
      http.post('/api/v1/assistant/chat', ({ request: incoming }) => {
        serverSignal = incoming.signal
        const stream = new ReadableStream<Uint8Array>({
          start(c) {
            controller = c
            c.enqueue(encoder.encode(frame('text', { delta: 'a' })))
          },
        })
        return sseResponse(stream)
      }),
    )
    const abort = new AbortController()
    const events: AssistantEvent[] = []
    const promise = streamChat(request, { signal: abort.signal, onEvent: (event) => events.push(event) })
    await vi.waitFor(() => expect(events).toHaveLength(1))
    abort.abort()
    await expect(promise).resolves.toBeUndefined()
    try {
      controller.enqueue(encoder.encode(frame('text', { delta: 'late' })))
    } catch {
      // The stream is already cancelled.
    }
    await vi.waitFor(() => expect(serverSignal?.aborted).toBe(true))
    expect(events).toEqual([{ type: 'text', delta: 'a' }])
  })

  it('does not use the 15 second timeout', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    try {
      let controller!: ReadableStreamDefaultController<Uint8Array>
      server.use(
        http.post('/api/v1/assistant/chat', () =>
          sseResponse(
            new ReadableStream<Uint8Array>({
              start(c) {
                controller = c
                c.enqueue(encoder.encode(frame('text', { delta: 'a' })))
              },
            }),
          ),
        ),
      )
      const events: AssistantEvent[] = []
      const promise = streamChat(request, { signal: new AbortController().signal, onEvent: (event) => events.push(event) })
      await vi.waitFor(() => expect(events).toHaveLength(1))
      await vi.advanceTimersByTimeAsync(20_000)
      controller.enqueue(encoder.encode(frame('text', { delta: 'b' }) + frame('done', { reason: 'stop' })))
      controller.close()
      await promise
      expect(events.map((event) => event.type)).toEqual(['text', 'text', 'done'])
    } finally {
      vi.useRealTimers()
    }
  })
})
