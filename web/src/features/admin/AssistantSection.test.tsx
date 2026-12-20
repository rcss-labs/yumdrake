import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { adminMe, assistantStatusFixture, mockState, server } from '../../test/server'
import { activityFixture, assistantUsageFixture } from '../../test/assistantUsageFixtures'
import { storedAdminView as storedView } from '../../test/assistantSettingsFixtures'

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

describe('the assistant admin section', () => {
  it('starts on the Overview tab with the status and the period', async () => {
    serve()
    serveUsage()
    await openShell()
    expect(screen.getByRole('tab', { name: 'Overview' })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByText('Running')).toBeInTheDocument()
    expect(await screen.findByText('Amazon Bedrock · eu-central-1')).toBeInTheDocument()
    expect(screen.getByText('anthropic.claude-haiku-5-5')).toBeInTheDocument()
    expect(screen.getByText('anthropic.claude-sonnet-5-5')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'This month' })).toHaveAttribute('aria-pressed', 'true')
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
    expect(screen.queryByRole('group', { name: 'Period' })).not.toBeInTheDocument()
  })

  it('opens on the tab and the period the address names', async () => {
    serve()
    const periods = serveUsage()
    await openShell('/admin/assistant?tab=usage&period=7d')
    expect(screen.getByRole('tab', { name: 'Usage' })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByRole('button', { name: 'Last 7 days' })).toHaveAttribute('aria-pressed', 'true')
    await waitFor(() => expect(periods).toEqual(['7d']))
  })

  it('changing the period asks for that period and keeps it in the address', async () => {
    serve()
    const periods = serveUsage()
    const { location } = await openShell()
    await waitFor(() => expect(periods).toEqual(['this_month']))
    await userEvent.click(screen.getByRole('button', { name: 'Last 30 days' }))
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
    // "Change limits" lands on the Limits section.
    expect(await screen.findByLabelText('Monthly cap')).toBeInTheDocument()
    expect(new URLSearchParams(location().search).get('section')).toBe('limits')
  })

  it('Settings works while the usage endpoint answers 500', async () => {
    serve()
    server.use(
      http.get('/api/v1/admin/assistant/usage', () => HttpResponse.json({ error: { code: 'internal', message: 'boom' } }, { status: 500 })),
    )
    await openShell('/admin/assistant?tab=settings')
    expect(await screen.findByLabelText('AWS region')).toBeInTheDocument()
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
