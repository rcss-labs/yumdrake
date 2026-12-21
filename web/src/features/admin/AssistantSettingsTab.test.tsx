import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import type { AssistantAdminView, AssistantChangesView, AssistantPrices, AssistantSettings, AssistantUsageView } from '../../api/types'
import { assistantUsageFixture } from '../../test/assistantUsageFixtures'
import { changesFixture, livePrices, storedAdminView, storedSettings } from '../../test/assistantSettingsFixtures'
import { renderApp } from '../../test/render'
import { adminMe, assistantStatusFixture, mockState, server } from '../../test/server'

const available = {
  ...assistantStatusFixture,
  available: true,
  enabled: true,
  may_use: true,
  provider: 'bedrock',
  models: { fast: 'anthropic.claude-haiku-5-5', deep: 'anthropic.claude-sonnet-5-5' },
}

interface Served {
  view?: AssistantAdminView
  usage?: AssistantUsageView
  changes?: AssistantChangesView
  testAnswer?: { ok: boolean; reply?: string; error?: string }
  /** Resolves when the test should answer; lets a test look at the running state. */
  holdTest?: Promise<void>
  /** What the next GET of the admin view answers once Check now was pressed. */
  refreshed?: AssistantPrices
}

/** Serves what the Settings screen reads and records every PUT and every refresh. */
function serve({ view = storedAdminView, usage = assistantUsageFixture, changes = changesFixture, testAnswer = { ok: true, reply: 'Hello' }, holdTest, refreshed }: Served = {}) {
  const saved: AssistantSettings[] = []
  const refreshes: string[] = []
  let current = view
  server.use(
    http.get('/api/v1/admin/assistant', () => HttpResponse.json(current)),
    http.put('/api/v1/admin/assistant', async ({ request }) => {
      const body = (await request.json()) as AssistantSettings
      saved.push(body)
      current = { ...current, settings: body }
      return HttpResponse.json(body)
    }),
    http.post('/api/v1/admin/assistant/test', async () => {
      await holdTest
      return HttpResponse.json(testAnswer)
    }),
    http.post('/api/v1/admin/assistant/prices/refresh', () => {
      refreshes.push('refresh')
      if (refreshed) current = { ...current, prices: refreshed }
      return HttpResponse.json(current.prices)
    }),
    http.get('/api/v1/admin/assistant/usage', () => HttpResponse.json(usage)),
    http.get('/api/v1/admin/assistant/changes', () => HttpResponse.json(changes)),
  )
  return { saved, refreshes }
}

async function openSettings(section = '') {
  mockState().assistantStatus = available
  const route = `/admin/assistant?tab=settings${section ? `&section=${section}` : ''}`
  const rendered = renderApp(<App />, { route, me: adminMe })
  await screen.findByRole('navigation', { name: 'Settings sections' })
  return rendered
}

const priceGroup = (name: string) => screen.getByRole('group', { name })

describe('the Settings screen: sections', () => {
  it('opens on Provider and lists the six sections', async () => {
    serve()
    await openSettings()
    const nav = screen.getByRole('navigation', { name: 'Settings sections' })
    expect(within(nav).getAllByRole('button').map((button) => button.textContent?.split(/(?=[A-Z][a-z]+ )/)[0])).toHaveLength(6)
    expect(within(nav).getByRole('button', { name: /^Provider/ })).toHaveAttribute('aria-current', 'true')
    expect(await screen.findByLabelText('AWS region')).toHaveValue('eu-central-1')
  })

  it('picking a section shows it and keeps the choice in the address', async () => {
    serve()
    const { location } = await openSettings()
    await screen.findByLabelText('AWS region')
    await userEvent.click(screen.getByRole('button', { name: /^Limits/ }))
    expect(await screen.findByLabelText('Monthly cap')).toBeInTheDocument()
    expect(screen.queryByLabelText('AWS region')).not.toBeInTheDocument()
    expect(new URLSearchParams(location().search).get('section')).toBe('limits')
  })

  it('the Features section hints how many features and tools are on, and saves a switch', async () => {
    const { saved } = serve()
    await openSettings('features')
    const nav = () => screen.getByRole('navigation', { name: 'Settings sections' })
    await waitFor(() => expect(within(nav()).getByRole('button', { name: /^Features/ })).toHaveTextContent('4 of 4 features · 6 of 6 tools'))
    await userEvent.click(await screen.findByRole('button', { name: /^Runs/ }))
    await userEvent.click(screen.getByRole('switch', { name: 'get_plan for everyone' }))
    expect(within(nav()).getByRole('button', { name: /^Features/ })).toHaveTextContent('3 of 4 features · 5 of 6 tools')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(saved).toHaveLength(1))
    expect(saved[0]?.features).toEqual({ off: [], categories_off: [], tools_off: ['get_plan'] })
  })

  it('opens the section the address names', async () => {
    serve()
    await openSettings('limits')
    expect(await screen.findByLabelText('Per person per day')).toBeInTheDocument()
  })

  it('shows the sections and a placeholder in each card while the settings load', async () => {
    let release = () => {}
    const gate = new Promise<void>((resolve) => {
      release = resolve
    })
    serve()
    server.use(
      http.get('/api/v1/admin/assistant', async () => {
        await gate
        return HttpResponse.json(storedAdminView)
      }),
    )
    await openSettings()
    expect(screen.getAllByText('Loading').length).toBeGreaterThanOrEqual(2)
    release()
    expect(await screen.findByLabelText('AWS region')).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByText('Loading')).not.toBeInTheDocument())
  })
})

describe('the Settings screen: provider', () => {
  it('choosing a provider card changes the credential field', async () => {
    serve()
    await openSettings()
    await userEvent.click(await screen.findByRole('button', { name: /^Anthropic API/ }))
    expect(screen.getByRole('button', { name: /^Anthropic API/ })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByLabelText('Secret name')).toHaveValue('yumdrake/assistant/')
    expect(screen.queryByLabelText('AWS region')).not.toBeInTheDocument()
  })

  it('Enabled is a switch', async () => {
    serve()
    await openSettings()
    const enabled = await screen.findByRole('switch', { name: 'Enabled' })
    expect(enabled).toBeChecked()
    await userEvent.click(enabled)
    expect(enabled).not.toBeChecked()
  })

  it('Test shows that it is running, then the reply with how long it took', async () => {
    let release = () => {}
    const holdTest = new Promise<void>((resolve) => {
      release = resolve
    })
    serve({ holdTest })
    await openSettings()
    await userEvent.click(await screen.findByRole('button', { name: 'Test' }))
    expect(await screen.findByText('Testing the provider…')).toBeInTheDocument()
    release()
    expect(await screen.findByText('Hello')).toBeInTheDocument()
    expect(screen.getByText('The provider answered')).toBeInTheDocument()
    expect(screen.getByText(/in \d+(\.\d)? s/)).toBeInTheDocument()
  })

  it('Test shows the error', async () => {
    serve({ testAnswer: { ok: false, error: 'access denied' } })
    await openSettings()
    await userEvent.click(await screen.findByRole('button', { name: 'Test' }))
    expect(await screen.findByText('access denied')).toBeInTheDocument()
    expect(screen.getByText('The provider did not answer')).toBeInTheDocument()
  })

  it('a provider whose key is in the environment shows the note and no field', async () => {
    serve({ view: { ...storedAdminView, env_keys: ['anthropic'] } })
    await openSettings()
    await userEvent.click(await screen.findByRole('button', { name: /^Anthropic API/ }))
    expect(screen.getByText('Set in the environment')).toBeInTheDocument()
    expect(screen.queryByLabelText('Secret name')).not.toBeInTheDocument()
  })
})

describe('the Settings screen: models and their prices', () => {
  it('shows each slot\'s price from the server, read-only, with its source and when it was checked', async () => {
    serve()
    await openSettings('models')
    const fast = await screen.findByRole('group', { name: 'Summaries and chat price' })
    expect(within(fast).getByText('$1.00')).toBeInTheDocument()
    expect(within(fast).getByText('$5.00')).toBeInTheDocument()
    expect(within(fast).getByText('Live')).toBeInTheDocument()
    expect(within(fast).getByText(/AWS Price List/)).toBeInTheDocument()
    expect(within(fast).getByText(/Checked/)).toBeInTheDocument()
    const deep = priceGroup('Root cause and jobs price')
    expect(within(deep).getByText('$3.30')).toBeInTheDocument()
    expect(within(deep).getByText('$16.50')).toBeInTheDocument()
  })

  it('has no field to type a price into', async () => {
    serve()
    await openSettings('models')
    await screen.findByRole('group', { name: 'Summaries and chat price' })
    expect(screen.queryAllByRole('spinbutton')).toHaveLength(0)
    expect(screen.queryByLabelText(/^(Input|Output)$/)).not.toBeInTheDocument()
  })

  it('Check now asks the server to look the prices up again and shows the new values', async () => {
    const { refreshes } = serve({
      refreshed: { ...livePrices, fast: { ...livePrices.fast, in: 0.8, out: 4 } },
    })
    await openSettings('models')
    await screen.findByRole('group', { name: 'Summaries and chat price' })
    await userEvent.click(screen.getByRole('button', { name: 'Check now' }))
    await waitFor(() => expect(within(priceGroup('Summaries and chat price')).getByText('$0.80')).toBeInTheDocument())
    expect(refreshes).toHaveLength(1)
  })

  it('a stale price says it is old and still used; a missing one says it could not be found', async () => {
    const prices: AssistantPrices = {
      checked_at: '2026-12-20T08:00:00Z',
      fast: { ...livePrices.fast, state: 'stale', fetched_at: '2026-12-10T08:00:00Z' },
      deep: { ...livePrices.deep, in: 0, out: 0, state: 'missing', fetched_at: null, error: 'model not in the price list' },
    }
    serve({ view: { ...storedAdminView, prices } })
    await openSettings('models')
    const fast = await screen.findByRole('group', { name: 'Summaries and chat price' })
    expect(within(fast).getByText('Stale')).toBeInTheDocument()
    expect(within(fast).getByText(/still used/)).toBeInTheDocument()
    const deep = priceGroup('Root cause and jobs price')
    expect(within(deep).getByText('Missing')).toBeInTheDocument()
    expect(within(deep).getByText(/model not in the price list/)).toBeInTheDocument()
    expect(within(deep).queryByText('$0.00')).not.toBeInTheDocument()
  })

  it('a changed model says its price is looked up when the settings are saved', async () => {
    serve()
    await openSettings('models')
    await userEvent.click(await screen.findByLabelText('Summaries and chat'))
    await userEvent.click(await screen.findByRole('option', { name: 'Claude Opus 5.5' }))
    expect(within(priceGroup('Summaries and chat price')).getByText(/looked up when you save/)).toBeInTheDocument()
  })
})

describe('the Settings screen: access', () => {
  it('shows the groups that may use it, with their members, and where to add one', async () => {
    serve()
    await openSettings('access')
    expect(await screen.findByText('Platform · 8')).toBeInTheDocument()
    expect(screen.getByText('Backend · 14')).toBeInTheDocument()
    expect(screen.getByText(/34 people may use it through these groups/)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Add group' })).toHaveAttribute('href', '/admin/groups')
  })

  it('the access ceiling is chosen on cards', async () => {
    const { saved } = serve()
    await openSettings('access')
    await userEvent.click(await screen.findByRole('button', { name: /^Suggest actions/ }))
    expect(screen.getByRole('button', { name: /^Suggest actions/ })).toHaveAttribute('aria-pressed', 'true')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(saved[0]?.level).toBe('suggest'))
  })
})

describe('the Settings screen: data policy', () => {
  it('the default Bedrock-only-with-redaction policy round-trips unchanged', async () => {
    const { saved } = serve()
    await openSettings('policy')
    const row = (await screen.findByRole('group', { name: 'prod' })).closest('tr') as HTMLElement
    expect(within(row).getByRole('button', { name: 'Bedrock only' })).toHaveAttribute('aria-pressed', 'true')
    expect(within(row).getByRole('switch', { name: 'Redact values for prod' })).toBeChecked()
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(saved).toHaveLength(1))
    expect(saved[0]?.policy).toEqual(storedSettings.policy)
  })

  it("changing one row's choice or its redact switch changes only that row", async () => {
    const { saved } = serve()
    await openSettings('policy')
    const prod = (await screen.findByRole('group', { name: 'prod' })).closest('tr') as HTMLElement
    await userEvent.click(within(prod).getByRole('button', { name: 'Any provider' }))
    const staging = screen.getByRole('group', { name: 'staging' }).closest('tr') as HTMLElement
    await userEvent.click(within(staging).getByRole('switch', { name: 'Redact values for staging' }))
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(saved).toHaveLength(1))
    expect(saved[0]?.policy).toEqual({
      default: { send: 'bedrock_only', redact: true },
      labels: { prod: { send: 'any', redact: true }, staging: { send: 'bedrock_only', redact: false } },
    })
  })
})

describe('the Settings screen: limits', () => {
  it('the cap shows what is used and projected, and the other limits what they mean', async () => {
    serve({ view: { ...storedAdminView, settings: { ...storedSettings, budget: { monthly_usd: 150, daily_units: 119000, turn_units: 40000 } } } })
    await openSettings('limits')
    expect(await screen.findByText('$27.10 used this month · $117.80 projected')).toBeInTheDocument()
    expect(screen.getByRole('meter', { name: 'Month budget' })).toHaveAttribute('aria-valuenow', '27.1')
    expect(screen.getByText(/about 10 answers/)).toBeInTheDocument()
    const hits = assistantUsageFixture.people.reduce((sum, person) => sum + person.limit_hits, 0)
    expect(screen.getByText(new RegExp(`reached ${hits} times this month`))).toBeInTheDocument()
    expect(screen.getByText(/longest so far 31,200/)).toBeInTheDocument()
  })

  it('works when the usage cannot be read', async () => {
    serve()
    server.use(http.get('/api/v1/admin/assistant/usage', () => HttpResponse.json({ error: { code: 'internal', message: 'boom' } }, { status: 500 })))
    await openSettings('limits')
    expect(await screen.findByLabelText('Monthly cap')).toHaveValue(50)
    expect(screen.getByText(/\$27\.10 used this month/)).toBeInTheDocument()
  })

  it('a value out of range blocks Save and says why, on its own field', async () => {
    serve()
    await openSettings('limits')
    const cap = await screen.findByLabelText('Monthly cap')
    await userEvent.clear(cap)
    await userEvent.type(cap, '5000')
    expect(await screen.findByText('The monthly cap is from 0 to 1000 dollars')).toBeInTheDocument()
    expect(cap).toHaveAttribute('aria-describedby', expect.stringContaining('-error'))
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
  })

  it('a monthly cap needs no prices set by hand', async () => {
    const { saved } = serve()
    await openSettings('limits')
    const cap = await screen.findByLabelText('Monthly cap')
    await userEvent.clear(cap)
    await userEvent.type(cap, '5')
    expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled()
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(saved[0]?.budget.monthly_usd).toBe(5))
  })
})

describe('the Settings screen: save bar and side panel', () => {
  it('Discard restores what was loaded', async () => {
    serve()
    await openSettings()
    const enabled = await screen.findByRole('switch', { name: 'Enabled' })
    await userEvent.click(enabled)
    expect(screen.getByText('You have unsaved changes.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Discard' }))
    expect(screen.getByRole('switch', { name: 'Enabled' })).toBeChecked()
    expect(screen.queryByText('You have unsaved changes.')).not.toBeInTheDocument()
  })

  it('Save sends the whole settings in one PUT and says so', async () => {
    const { saved } = serve()
    await openSettings()
    await userEvent.click(await screen.findByRole('switch', { name: 'Enabled' }))
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(saved).toEqual([{ ...storedSettings, enabled: false }]))
    expect(await screen.findByText('Settings saved')).toBeInTheDocument()
  })

  it("shows the server's refusal", async () => {
    serve()
    server.use(
      http.put('/api/v1/admin/assistant', () =>
        HttpResponse.json({ error: { code: 'bad_request', message: 'budget.daily_units is out of range' } }, { status: 400 }),
      ),
    )
    await openSettings()
    await userEvent.click(await screen.findByRole('button', { name: 'Save' }))
    expect(await screen.findByText('budget.daily_units is out of range')).toBeInTheDocument()
  })

  it('the aside shows the estimate by slot and the latest changes', async () => {
    serve()
    await openSettings()
    const estimate = await screen.findByRole('complementary', { name: 'Estimate and changes' })
    expect(await within(estimate).findByText('$42.00')).toBeInTheDocument()
    expect(within(estimate).getByText('Fast · 460 answers')).toBeInTheDocument()
    expect(within(estimate).getByText('$6.40')).toBeInTheDocument()
    expect(within(estimate).getByText('Deep · 186 answers')).toBeInTheDocument()
    expect(within(estimate).getByText('$35.60')).toBeInTheDocument()
    expect(await within(estimate).findByText(/Root cause and jobs model/)).toBeInTheDocument()
    expect(within(estimate).getAllByText(/Pavel R\./)).toHaveLength(2)
    expect(within(estimate).getByText(/Monthly cap/)).toBeInTheDocument()
  })

  it('an empty list of changes shows no heading for it', async () => {
    serve({ changes: { items: [] } })
    await openSettings()
    const estimate = await screen.findByRole('complementary', { name: 'Estimate and changes' })
    await within(estimate).findByText('$42.00')
    expect(within(estimate).queryByText('Recent changes')).not.toBeInTheDocument()
  })
})
