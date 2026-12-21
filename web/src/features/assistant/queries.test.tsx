import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderHook, waitFor } from '@testing-library/react'
import { http, HttpResponse } from 'msw'
import type { ReactNode } from 'react'
import { describe, expect, it } from 'vitest'
import type { AssistantAdminView, AssistantSettings, AssistantStatus } from '../../api/types'
import { assistantUsageFixture, personUsageFixture } from '../../test/assistantUsageFixtures'
import { storedAdminView } from '../../test/assistantSettingsFixtures'
import { failNext, mockState, server } from '../../test/server'
import { useAssistantSubjectUsage, useAssistantUsage } from '../admin/assistantUsageQueries'
import { useAssistantAdmin, useAssistantStatus, useSaveAssistantSettings, useTestAssistant } from './queries'

function wrapper({ children }: { children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>
}

const status: AssistantStatus = {
  available: true,
  enabled: true,
  may_use: true,
  level: 'suggest',
  provider: 'bedrock',
  models: { fast: 'fast-model', deep: 'deep-model' },
  day_used: 3,
  day_cap: 50,
  month_exhausted: false,
  day_resets_at: '2026-12-21T00:00:00Z',
  month_resets_at: '2027-01-01T00:00:00Z',
  features_off: [],
}

const settings = {
  enabled: true,
  level: 'explain',
  provider: 'bedrock',
  providers: { bedrock: { region: 'us-east-1' }, anthropic: { key_secret: '' }, openai: { key_secret: '' }, gemini: { key_secret: '' } },
  models: { fast: 'fast-model', deep: 'deep-model' },
  prices: { fast: { in: 1, out: 2 }, deep: { in: 3, out: 4 } },
  policy: { default: { read: true, redact: false }, labels: {} },
  budget: { monthly_usd: 100, daily_units: 50, turn_units: 5 },
} as unknown as AssistantSettings

const adminView: AssistantAdminView = {
  ...storedAdminView,
  settings,
  month_used_usd: 1.5,
  env_keys: [],
  secrets_prefix: 'yumdrake/assistant',
  labels: [],
  prices: {
    checked_at: null,
    fast: { model: 'fast-model', in: 0, out: 0, source: '', rate: '', state: 'missing', fetched_at: null, error: '' },
    deep: { model: 'deep-model', in: 0, out: 0, source: '', rate: '', state: 'missing', fetched_at: null, error: '' },
  },
}

describe('assistant status query', () => {
  it('returns the status', async () => {
    mockState().assistantStatus = status
    const { result } = renderHook(() => useAssistantStatus(), { wrapper })
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    expect(result.current.data).toEqual(status)
  })

  it('a failed status request leaves data undefined', async () => {
    failNext('GET', '/api/v1/assistant/status', 500, 'internal')
    const { result } = renderHook(() => useAssistantStatus(), { wrapper })
    await waitFor(() => expect(result.current.isError).toBe(true))
    expect(result.current.data).toBeUndefined()
  })
})

describe('assistant settings mutation', () => {
  it('saving invalidates the admin view and the status', async () => {
    const hits = { adminGet: 0, status: 0 }
    server.use(
      http.get('/api/v1/admin/assistant', () => {
        hits.adminGet += 1
        return HttpResponse.json(adminView)
      }),
      http.get('/api/v1/assistant/status', () => {
        hits.status += 1
        return HttpResponse.json(status)
      }),
      http.put('/api/v1/admin/assistant', () => HttpResponse.json(adminView)),
    )
    const { result } = renderHook(
      () => ({ admin: useAssistantAdmin(), status: useAssistantStatus(), save: useSaveAssistantSettings() }),
      { wrapper },
    )
    await waitFor(() => expect(result.current.admin.isSuccess && result.current.status.isSuccess).toBe(true))
    expect(hits).toEqual({ adminGet: 1, status: 1 })

    await result.current.save.mutateAsync(settings)

    await waitFor(() => expect(hits).toEqual({ adminGet: 2, status: 2 }))
  })
})

describe('assistant settings mutation and usage', () => {
  it('saving requests the usage screens again, detail queries included', async () => {
    const hits = { usage: 0, person: 0 }
    server.use(
      http.get('/api/v1/admin/assistant/usage', () => {
        hits.usage += 1
        return HttpResponse.json(assistantUsageFixture)
      }),
      http.get('/api/v1/admin/assistant/usage/people/:id', () => {
        hits.person += 1
        return HttpResponse.json(personUsageFixture)
      }),
      http.put('/api/v1/admin/assistant', () => HttpResponse.json(adminView)),
    )
    const { result } = renderHook(
      () => ({ usage: useAssistantUsage('this_month'), person: useAssistantSubjectUsage('people', 11, 'this_month'), save: useSaveAssistantSettings() }),
      { wrapper },
    )
    await waitFor(() => expect(result.current.usage.isSuccess && result.current.person.isSuccess).toBe(true))
    expect(hits).toEqual({ usage: 1, person: 1 })

    await result.current.save.mutateAsync(settings)

    await waitFor(() => expect(hits).toEqual({ usage: 2, person: 2 }))
  })
})

describe('assistant test mutation', () => {
  it('test returns the reply', async () => {
    server.use(http.post('/api/v1/admin/assistant/test', () => HttpResponse.json({ ok: true, reply: 'Hello from the model', error: '' })))
    const { result } = renderHook(() => useTestAssistant(), { wrapper })
    const reply = await result.current.mutateAsync({ provider: 'bedrock', model: 'anthropic.claude-sonnet-5-5', config: { region: 'eu-central-1' } })
    expect(reply).toEqual({ ok: true, reply: 'Hello from the model', error: '' })
  })
})
