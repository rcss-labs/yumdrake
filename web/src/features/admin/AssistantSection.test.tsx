import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import type { AssistantAdminView, AssistantPriceSlot, AssistantSettings } from '../../api/types'
import { renderApp } from '../../test/render'
import { adminMe, assistantStatusFixture, mockState, server } from '../../test/server'
import { selectedValue } from '../../test/select'
import { activityFixture, assistantUsageFixture } from '../../test/assistantUsageFixtures'
import { BEDROCK_MODELS } from './assistantForm'

const storedSettings: AssistantSettings = {
  enabled: true,
  level: 'explain',
  provider: 'bedrock',
  providers: {
    bedrock: { region: 'eu-central-1' },
    anthropic: { key_secret: '' },
    openai: { key_secret: '' },
    gemini: { key_secret: '' },
  },
  models: { fast: 'anthropic.claude-haiku-5-5', deep: 'anthropic.claude-sonnet-5-5' },
  prices: { fast: { in: 1, out: 5 }, deep: { in: 3, out: 15 } },
  policy: { default: { send: 'bedrock_only', redact: true }, labels: {} },
  budget: { monthly_usd: 0, daily_units: 1000, turn_units: 10000 },
}

const storedView: AssistantAdminView = {
  settings: storedSettings,
  month_used_usd: 12.5,
  env_keys: [],
  secrets_prefix: 'yumdrake/assistant/',
  labels: ['prod', 'staging'],
  prices: {
    checked_at: '2026-12-20T08:00:00Z',
    fast: { model: 'anthropic.claude-haiku-5-5', in: 1, out: 5, source: 'aws_price_list', rate: 'regional', state: 'live', fetched_at: '2026-12-20T08:00:00Z', error: '' },
    deep: { model: 'anthropic.claude-sonnet-5-5', in: 3, out: 15, source: 'aws_price_list', rate: 'regional', state: 'live', fetched_at: '2026-12-20T08:00:00Z', error: '' },
  },
}

const available = {
  ...assistantStatusFixture,
  available: true,
  enabled: true,
  may_use: true,
  provider: 'bedrock',
  models: { fast: 'anthropic.claude-haiku-5-5', deep: 'anthropic.claude-sonnet-5-5' },
}

/** Serves the admin view and records every body the form sends. */
function serve({ view = storedView, saveStatus = 200, saveError = '', testAnswer = { ok: true, reply: 'Hello', error: '' } } = {}) {
  const saved: unknown[] = []
  const tested: unknown[] = []
  server.use(
    http.get('/api/v1/admin/assistant', () => HttpResponse.json(view)),
    http.put('/api/v1/admin/assistant', async ({ request }) => {
      const body = await request.json()
      saved.push(body)
      if (saveStatus !== 200) {
        return HttpResponse.json({ error: { code: 'bad_request', message: saveError } }, { status: saveStatus })
      }
      return HttpResponse.json(body)
    }),
    http.post('/api/v1/admin/assistant/test', async ({ request }) => {
      tested.push(await request.json())
      return HttpResponse.json(testAnswer)
    }),
  )
  return { saved, tested }
}

/** Serves the usage screen's answer and records the period each request asked for. */
function serveUsage(usage = assistantUsageFixture) {
  const periods: Array<string | null> = []
  server.use(
    http.get('/api/v1/admin/assistant/usage', ({ request }) => {
      periods.push(new URL(request.url).searchParams.get('period'))
      return HttpResponse.json(usage)
    }),
  )
  return periods
}

async function openShell(route = '/admin/assistant') {
  mockState().assistantStatus = available
  const rendered = renderApp(<App />, { route, me: adminMe })
  await screen.findByRole('tablist', { name: 'Assistant sections' })
  return rendered
}

/** Opens the page, then its Settings tab. */
async function openSection() {
  serveUsage()
  const rendered = await openShell()
  await userEvent.click(screen.getByRole('tab', { name: 'Settings' }))
  await screen.findByLabelText('AWS region')
  return rendered
}

describe('the assistant admin section', () => {
  it('loads the stored settings', async () => {
    serve()
    await openSection()
    expect(screen.getByRole('radio', { name: 'Amazon Bedrock' })).toBeChecked()
    expect(screen.getByLabelText('AWS region')).toHaveValue('eu-central-1')
    expect(selectedValue(screen.getByLabelText('Summaries and chat'))).toBe('anthropic.claude-haiku-5-5')
  })

  it('saving sends the whole settings object', async () => {
    const { saved } = serve()
    await openSection()
    await userEvent.click(screen.getByRole('checkbox', { name: 'Enabled' }))
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(saved).toEqual([{ ...storedSettings, enabled: false }]))
  })

  it('shows what each model costs, looked up, with no price to type', async () => {
    serve()
    await openSection()
    expect(screen.queryByRole('spinbutton', { name: /input|output/i })).not.toBeInTheDocument()
    expect(screen.getByText(/\$1 in \/ \$5 out per million tokens/)).toBeInTheDocument()
    expect(screen.getByText(/\$3 in \/ \$15 out per million tokens/)).toBeInTheDocument()
  })

  it('a missing price says why instead of showing numbers', async () => {
    const missing: AssistantPriceSlot = { model: 'anthropic.claude-sonnet-5-5', in: 0, out: 0, source: '', rate: '', state: 'missing', fetched_at: null, error: 'the assistant service is too old to look up prices' }
    serve({ view: { ...storedView, prices: { ...storedView.prices, deep: missing } } })
    await openSection()
    expect(screen.getByText(/too old to look up prices/)).toBeInTheDocument()
  })

  it('a monthly cap can be saved with no prices set', async () => {
    const none = { fast: { in: 0, out: 0 }, deep: { in: 0, out: 0 } }
    const { saved } = serve({ view: { ...storedView, settings: { ...storedSettings, prices: none } } })
    await openSection()
    const cap = screen.getByLabelText('Monthly cap')
    await userEvent.clear(cap)
    await userEvent.type(cap, '5')
    expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled()
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(saved).toHaveLength(1))
  })

  it('Bedrock offers only the listed models', async () => {
    serve()
    await openSection()
    await userEvent.click(screen.getByLabelText('Summaries and chat'))
    const listbox = await screen.findByRole('listbox')
    expect(within(listbox).getAllByRole('option').map((option) => option.textContent?.trim())).toEqual(
      BEDROCK_MODELS.map((model) => model.label),
    )
    await userEvent.keyboard('{Escape}')
  })

  it('a provider whose key is in the environment shows the note and no field', async () => {
    serve({ view: { ...storedView, env_keys: ['anthropic'] } })
    await openSection()
    await userEvent.click(screen.getByRole('radio', { name: 'Anthropic API' }))
    expect(screen.getByText('Set in the environment')).toBeInTheDocument()
    expect(screen.queryByLabelText('Secret name')).not.toBeInTheDocument()
  })

  it('Test shows the reply and sends the provider, the deep model and the credential field', async () => {
    const { tested } = serve()
    await openSection()
    await userEvent.click(screen.getByRole('button', { name: 'Test' }))
    expect(await screen.findByText('Hello')).toBeInTheDocument()
    expect(tested).toEqual([{ provider: 'bedrock', model: 'anthropic.claude-sonnet-5-5', config: { region: 'eu-central-1' } }])
  })

  it('Test shows the error', async () => {
    serve({ testAnswer: { ok: false, reply: '', error: 'access denied' } })
    await openSection()
    await userEvent.click(screen.getByRole('button', { name: 'Test' }))
    expect(await screen.findByText('access denied')).toBeInTheDocument()
  })

  it("the server's refusal is shown", async () => {
    serve({ saveStatus: 400, saveError: 'budget.daily_units is out of range' })
    await openSection()
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('budget.daily_units is out of range')).toBeInTheDocument()
  })

  it("shows the month's use", async () => {
    serve()
    await openSection()
    expect(screen.getByText('Used this month: $12.50')).toBeInTheDocument()
  })

  it('starts on the Overview tab with the status and the period', async () => {
    serve()
    serveUsage()
    await openShell()
    expect(screen.getByRole('tab', { name: 'Overview' })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByText('Running')).toBeInTheDocument()
    expect(screen.getByText('anthropic.claude-sonnet-5-5 via bedrock')).toBeInTheDocument()
    expect(selectedValue(screen.getByLabelText('Period'))).toBe('this_month')
  })

  it('switching tabs keeps the choice in the address', async () => {
    serve()
    serveUsage()
    const { location } = await openShell()
    await userEvent.click(screen.getByRole('tab', { name: 'Usage' }))
    expect(screen.getByRole('tab', { name: 'Usage' })).toHaveAttribute('aria-selected', 'true')
    expect(new URLSearchParams(location().search).get('tab')).toBe('usage')
    await userEvent.click(screen.getByRole('tab', { name: 'Settings' }))
    expect(new URLSearchParams(location().search).get('tab')).toBe('settings')
    expect(await screen.findByLabelText('AWS region')).toBeInTheDocument()
  })

  it('opens on the tab and the period the address names', async () => {
    serve()
    const periods = serveUsage()
    await openShell('/admin/assistant?tab=usage&period=7d')
    expect(screen.getByRole('tab', { name: 'Usage' })).toHaveAttribute('aria-selected', 'true')
    expect(selectedValue(screen.getByLabelText('Period'))).toBe('7d')
    await waitFor(() => expect(periods).toEqual(['7d']))
  })

  it('changing the period asks for that period and keeps it in the address', async () => {
    serve()
    const periods = serveUsage()
    const { location } = await openShell()
    await waitFor(() => expect(periods).toEqual(['this_month']))
    await userEvent.click(screen.getByLabelText('Period'))
    await userEvent.click(await screen.findByRole('option', { name: 'Last 30 days' }))
    await waitFor(() => expect(periods).toEqual(['this_month', '30d']))
    expect(new URLSearchParams(location().search).get('period')).toBe('30d')
  })

  it('shows the alerts above the Overview and Usage tabs only', async () => {
    serve()
    serveUsage()
    await openShell()
    expect(await screen.findByText(/21 errors happened on/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('tab', { name: 'Usage' }))
    expect(screen.getByText(/21 errors happened on/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('tab', { name: 'Activity' }))
    expect(screen.queryByText(/21 errors happened on/)).not.toBeInTheDocument()
  })

  it('"See those answers" opens Activity filtered to errors, "Change limits" opens Settings', async () => {
    serve()
    serveUsage()
    const { location } = await openShell()
    await userEvent.click(await screen.findByRole('button', { name: 'See those answers' }))
    expect(screen.getByRole('tab', { name: 'Activity' })).toHaveAttribute('aria-selected', 'true')
    expect(new URLSearchParams(location().search).get('outcome')).toBe('error')
    await userEvent.click(screen.getByRole('tab', { name: 'Overview' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Change limits' }))
    expect(screen.getByRole('tab', { name: 'Settings' })).toHaveAttribute('aria-selected', 'true')
    expect(await screen.findByLabelText('AWS region')).toBeInTheDocument()
  })
  it('Settings works while the usage endpoint answers 500, and does not request usage', async () => {
    serve()
    let usageRequests = 0
    server.use(
      http.get('/api/v1/admin/assistant/usage', () => {
        usageRequests += 1
        return HttpResponse.json({ error: { code: 'internal', message: 'boom' } }, { status: 500 })
      }),
    )
    await openShell('/admin/assistant?tab=settings')
    expect(await screen.findByLabelText('AWS region')).toBeInTheDocument()
    expect(usageRequests).toBe(0)
  })

  it('Activity lists answers while the usage endpoint answers 500', async () => {
    serve()
    server.use(
      http.get('/api/v1/admin/assistant/usage', () => HttpResponse.json({ error: { code: 'internal', message: 'boom' } }, { status: 500 })),
      http.get('/api/v1/admin/assistant/activity', () => HttpResponse.json(activityFixture)),
    )
    await openShell('/admin/assistant?tab=activity')
    expect(await screen.findByRole('table', { name: 'Assistant activity' })).toBeInTheDocument()
    expect(screen.getByLabelText('Person')).toBeInTheDocument()
  })

  it('ignores a user in the address that is not a positive number', async () => {
    serve()
    serveUsage()
    const users: Array<string | null> = []
    server.use(
      http.get('/api/v1/admin/assistant/activity', ({ request }) => {
        users.push(new URL(request.url).searchParams.get('user'))
        return HttpResponse.json(activityFixture)
      }),
    )
    await openShell('/admin/assistant?tab=activity&user=-5')
    await screen.findByRole('table', { name: 'Assistant activity' })
    expect(users).toEqual([null])
  })

  it('"See those answers" clears a person chosen earlier', async () => {
    serve()
    serveUsage()
    server.use(http.get('/api/v1/admin/assistant/activity', () => HttpResponse.json(activityFixture)))
    const { location } = await openShell('/admin/assistant?tab=overview&user=12')
    await userEvent.click(await screen.findByRole('button', { name: 'See those answers' }))
    const query = new URLSearchParams(location().search)
    expect(query.get('outcome')).toBe('error')
    expect(query.has('user')).toBe(false)
  })
})
