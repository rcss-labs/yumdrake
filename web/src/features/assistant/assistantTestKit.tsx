// Shared by the provider and panel tests: a status that turns the assistant on, a scripted chat answer and a button that opens it.
import { http, HttpResponse } from 'msw'
import type { AssistantChatRequest, AssistantStatus } from '../../api/types'
import { mockState, server } from '../../test/server'
import { useAssistant, type AssistantOpenRequest } from './context'

export const onStatus: AssistantStatus = {
  available: true,
  enabled: true,
  may_use: true,
  level: 'explain',
  provider: 'bedrock',
  models: { fast: 'haiku-fast', deep: 'sonnet-deep' },
  day_used: 1200,
  day_cap: 50000,
  month_exhausted: false,
  day_resets_at: '2026-12-21T00:00:00+02:00',
  month_resets_at: '2027-01-01T00:00:00+02:00',
  features_off: [],
}

export function setStatus(over: Partial<AssistantStatus> = {}) {
  mockState().assistantStatus = { ...onStatus, ...over }
}

const encoder = new TextEncoder()
export function frame(name: string, data: unknown): string {
  return `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`
}

/** Answers every chat request with the given frames and records the request bodies. */
export function answerChat(frames: string): AssistantChatRequest[] {
  const bodies: AssistantChatRequest[] = []
  server.use(
    http.post('/api/v1/assistant/chat', async ({ request }) => {
      bodies.push((await request.json()) as AssistantChatRequest)
      return new HttpResponse(encoder.encode(frames), { headers: { 'Content-Type': 'text/event-stream' } })
    }),
  )
  return bodies
}

export const simpleAnswer =
  frame('meta', { conversation_id: 'c1', provider: 'bedrock', model: 'haiku-fast' }) +
  frame('text', { delta: 'Because the plan failed.' }) +
  frame('done', { reason: 'stop' })

/** A button standing in for the page that asks for the assistant. */
export function Opener({ request, label = 'ask now' }: { request: AssistantOpenRequest; label?: string }) {
  const { open } = useAssistant()
  return (
    <button type="button" onClick={() => open(request)}>
      {label}
    </button>
  )
}
