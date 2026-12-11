import type { AssistantChatRequest, AssistantEvent } from '../../api/types'
import { S } from './strings'

const EVENT_NAMES: ReadonlySet<string> = new Set(['meta', 'tool', 'text', 'cite', 'card', 'risk', 'usage', 'error', 'done'])

/** Reads server-sent events from text chunks; frames end at a blank line. Unknown events and bad JSON are dropped. */
export function createSSEParser(onEvent: (event: AssistantEvent) => void): { push(chunk: string): void; end(): void } {
  let buffer = ''

  function emitFrame(frame: string): void {
    let name = ''
    const data: string[] = []
    for (const line of frame.split('\n')) {
      if (line === '' || line.startsWith(':')) {
        continue
      }
      const colon = line.indexOf(':')
      const field = colon === -1 ? line : line.slice(0, colon)
      let value = colon === -1 ? '' : line.slice(colon + 1)
      if (value.startsWith(' ')) {
        value = value.slice(1)
      }
      if (field === 'event') {
        name = value
      } else if (field === 'data') {
        data.push(value)
      }
    }
    if (!EVENT_NAMES.has(name) || data.length === 0) {
      return
    }
    let parsed: unknown
    try {
      parsed = JSON.parse(data.join('\n'))
    } catch {
      return
    }
    if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
      return
    }
    // The service sends cite and card payloads at the top level; the web's event shape nests them.
    if (name === 'cite') {
      onEvent({ type: 'cite', citation: parsed } as AssistantEvent)
    } else if (name === 'card') {
      onEvent({ type: 'card', card: parsed } as AssistantEvent)
    } else {
      onEvent({ ...parsed, type: name } as AssistantEvent)
    }
  }

  function drain(): void {
    buffer = buffer.replace(/\r\n?/g, '\n')
    let boundary = buffer.indexOf('\n\n')
    while (boundary !== -1) {
      emitFrame(buffer.slice(0, boundary))
      buffer = buffer.slice(boundary + 2)
      boundary = buffer.indexOf('\n\n')
    }
  }

  return {
    push(chunk) {
      // A lone \r at the end may be the first half of \r\n: keep it out of normalisation until more arrives.
      buffer += chunk
      if (buffer.endsWith('\r')) {
        const held = buffer.slice(0, -1)
        buffer = held
        drain()
        buffer += '\r'
        return
      }
      drain()
    },
    end() {
      buffer = buffer.replace(/\r\n?/g, '\n')
      if (buffer.trim() !== '') {
        emitFrame(buffer)
      }
      buffer = ''
    },
  }
}

export class AssistantRequestError extends Error {
  status: number
  code: string

  constructor(status: number, code: string, message: string) {
    super(message)
    this.name = 'AssistantRequestError'
    this.status = status
    this.code = code
  }
}

async function toRequestError(response: Response): Promise<AssistantRequestError> {
  let code = `http_${response.status}`
  let message = `The server answered with status ${response.status}`
  try {
    const parsed = JSON.parse(await response.text()) as { error?: { code?: unknown; message?: unknown } }
    if (typeof parsed.error?.code === 'string' && typeof parsed.error.message === 'string') {
      code = parsed.error.code
      message = parsed.error.message
    }
  } catch {
    // Not JSON (for example a gateway page): keep the fallback.
  }
  return new AssistantRequestError(response.status, code, message)
}

/**
 * Sends one chat turn and reports the answer's events as they arrive. There is no timeout: an answer may pause for long.
 * Resolves after `done` or the end of the body (emitting stream_lost first when `done` never came), and resolves quietly on abort.
 * Rejects with AssistantRequestError when the server refuses the request.
 */
export async function streamChat(
  request: AssistantChatRequest,
  options: { signal: AbortSignal; onEvent(event: AssistantEvent): void },
): Promise<void> {
  const { signal } = options
  if (signal.aborted) {
    return
  }
  let response: Response
  try {
    response = await fetch('/api/v1/assistant/chat', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { Accept: 'text/event-stream', 'Content-Type': 'application/json' },
      body: JSON.stringify(request),
      signal,
    })
  } catch {
    if (signal.aborted) {
      return
    }
    throw new AssistantRequestError(0, 'network', 'Could not reach the server. Check your connection and try again.')
  }
  if (response.status !== 200) {
    throw await toRequestError(response)
  }
  if (response.body === null) {
    options.onEvent({ type: 'error', code: 'stream_lost', message: S.streamLost })
    options.onEvent({ type: 'done', reason: 'error' })
    return
  }

  let finished = false
  const parser = createSSEParser((event) => {
    if (finished || signal.aborted) {
      return
    }
    options.onEvent(event)
    if (event.type === 'done') {
      finished = true
    }
  })
  const reader = response.body.getReader()
  const decoder = new TextDecoder()
  const cancel = () => {
    void reader.cancel().catch(() => undefined)
  }
  signal.addEventListener('abort', cancel, { once: true })
  try {
    while (!finished) {
      const { done, value } = await reader.read()
      if (done) {
        break
      }
      parser.push(decoder.decode(value, { stream: true }))
    }
    if (!finished) {
      parser.push(decoder.decode())
      parser.end()
    }
  } catch {
    if (!signal.aborted) {
      options.onEvent({ type: 'error', code: 'stream_lost', message: S.streamLost })
      options.onEvent({ type: 'done', reason: 'error' })
    }
    return
  } finally {
    signal.removeEventListener('abort', cancel)
  }
  if (signal.aborted) {
    return
  }
  if (finished) {
    cancel()
    return
  }
  options.onEvent({ type: 'error', code: 'stream_lost', message: S.streamLost })
  options.onEvent({ type: 'done', reason: 'error' })
}
