import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import type { AssistantAdminView, AssistantSettings } from '../../api/types'
import { renderApp } from '../../test/render'
import { adminMe, assistantStatusFixture, mockState, server } from '../../test/server'
import { selectedValue } from '../../test/select'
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
}

const available = { ...assistantStatusFixture, available: true, enabled: true, may_use: true }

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

async function openSection() {
  mockState().assistantStatus = available
  const rendered = renderApp(<App />, { route: '/admin/assistant', me: adminMe })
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

  it('a monthly cap without prices blocks Save and says why', async () => {
    serve({ view: { ...storedView, settings: { ...storedSettings, prices: { fast: { in: 0, out: 0 }, deep: { in: 0, out: 0 } } } } })
    await openSection()
    const cap = screen.getByLabelText('Monthly cap')
    await userEvent.clear(cap)
    await userEvent.type(cap, '5')
    expect(await screen.findByText('Set all four prices before a monthly cap')).toBeInTheDocument()
    expect(cap).toHaveAttribute('aria-describedby', expect.stringContaining('-error'))
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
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
})
