import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse, delay } from 'msw'
import { describe, expect, it } from 'vitest'
import { renderApp } from '../../test/render'
import { tile } from '../../test/tile'
import { requests, server } from '../../test/server'
import { stepBreakdownFixture } from '../../test/stepHealthFixtures'
import { formatDuration } from '../../ui'
import { StepHealthPage } from './StepHealthPage'

const breakdownPath = '/api/v1/analytics/step-health/breakdown'

function renderType(search = 'use=verify') {
  return renderApp(<StepHealthPage />, { route: `/step-health?${search}` })
}

function groupNames(table: HTMLElement) {
  return within(table)
    .getAllByRole('row')
    .slice(1)
    .map((row) => within(row).getAllByRole('link')[0]?.textContent)
}

describe('one step type', () => {
  it('drops the list filters of the groups and runs when it is grouped another way, and those of the runs when a group is opened', async () => {
    const user = userEvent.setup()
    const { location } = renderType('use=verify&groups-q=back&runs-q=old')
    const table = await screen.findByRole('table', { name: 'verify by service' })
    await user.click(within(table).getByRole('link', { name: 'backend-api' }))
    await waitFor(() => expect(location().search).toContain('group=backend-api'))
    expect(location().search).not.toContain('runs-q')
    expect(location().search).toContain('groups-q=back')
    await user.click(screen.getByRole('navigation', { name: 'Breadcrumb' }).querySelector('a[href*="use=verify"]') as HTMLElement)
    await screen.findByRole('table', { name: 'verify by service' })
    await user.click(within(screen.getByRole('group', { name: 'Group by' })).getByRole('button', { name: 'By job' }))
    await waitFor(() => expect(location().search).toContain('by=job'))
    expect(location().search).not.toContain('groups-q')
    expect(location().search).not.toContain('runs-')
  })

  it('has a breadcrumb back to the step types and a flaky tag in the title', async () => {
    renderType('use=verify&label=prod')
    await screen.findByRole('table', { name: 'verify by service' })
    const heading = screen.getByRole('heading', { level: 1, name: /verify/ })
    expect(within(heading).getByText('Flaky')).toBeInTheDocument()
    const crumbs = screen.getByRole('navigation', { name: 'Breadcrumb' })
    const back = within(crumbs).getByRole('link', { name: 'Step health' })
    expect(back).toHaveAttribute('href', '/step-health?label=prod')
    expect(within(crumbs).getByText('verify')).toBeInTheDocument()
  })

  it('shows the figures of the step type in five tiles', async () => {
    renderType()
    await screen.findByRole('table', { name: 'verify by service' })
    expect(within(tile('Attempts')).getByText('40')).toBeInTheDocument()
    expect(within(tile('Failure rate')).getByText('20.0%')).toBeInTheDocument()
    expect(within(tile('Failure rate')).getByText('8 failed attempts')).toBeInTheDocument()
    expect(within(tile('Passed on retry')).getByText('83%')).toBeInTheDocument()
    expect(within(tile('Passed on retry')).getByText('5 of 6 retries, nothing changed')).toBeInTheDocument()
    expect(within(tile('Median · p90')).getByText(formatDuration(95_000))).toBeInTheDocument()
    expect(within(tile('Median · p90')).getByText(`p90 ${formatDuration(240_000)}`)).toBeInTheDocument()
    expect(within(tile('Time lost')).getByText(formatDuration(1_860_000))).toBeInTheDocument()
  })

  it('charts its failures per day and ranks the time lost by service', async () => {
    renderType()
    await screen.findByRole('table', { name: 'verify by service' })
    expect(screen.getByRole('group', { name: 'Failures per day' })).toBeInTheDocument()
    const rank = screen.getByRole('region', { name: 'Time lost by service' })
    expect(within(rank).getAllByRole('link').map((link) => link.textContent)).toEqual(['backend-api', 'worker'])
  })

  it('lists one row per service with a link to its runs', async () => {
    renderType('use=verify&days=7')
    const table = await screen.findByRole('table', { name: 'verify by service' })
    expect(groupNames(table)).toEqual(['backend-api', 'worker'])
    const [first] = within(table).getAllByRole('row').slice(1)
    expect(within(first!).getByText('24.0%')).toBeInTheDocument()
    expect(within(first!).getByText('100% of 5')).toBeInTheDocument()
    expect(within(first!).getByText(formatDuration(1_500_000))).toBeInTheDocument()
    const link = new URL(within(first!).getByRole('link', { name: 'backend-api' }).getAttribute('href')!, 'http://x')
    expect(link.searchParams.get('use')).toBe('verify')
    expect(link.searchParams.get('group')).toBe('backend-api')
    expect(link.searchParams.get('days')).toBe('7')
  })

  it('sorts the services from the bar and filters them by flaky', async () => {
    const user = userEvent.setup()
    renderType()
    const table = await screen.findByRole('table', { name: 'verify by service' })
    await user.click(screen.getByRole('button', { name: /^Sort:/ }))
    await user.click(screen.getByRole('radio', { name: 'Service' }))
    await user.keyboard('{Escape}')
    expect(groupNames(table)).toEqual(['backend-api', 'worker'])
    await user.click(within(table).getByRole('button', { name: 'Service' }))
    expect(groupNames(table)).toEqual(['worker', 'backend-api'])
    await user.click(screen.getByRole('button', { name: 'Flaky' }))
    await user.click(within(screen.getByRole('dialog', { name: 'Flaky' })).getByRole('checkbox', { name: /^Flaky/ }))
    expect(screen.getByRole('status')).toHaveTextContent(/1 of 2 services/)
    expect(groupNames(table)).toEqual(['backend-api'])
  })

  it('switches between by service and by job and keeps it in the URL', async () => {
    const user = userEvent.setup()
    const { location } = renderType()
    await screen.findByRole('table', { name: 'verify by service' })
    const toggle = screen.getByRole('group', { name: 'Group by' })
    expect(within(toggle).getByRole('button', { name: 'By service' })).toHaveAttribute('aria-pressed', 'true')
    await user.click(within(toggle).getByRole('button', { name: 'By job' }))
    const table = await screen.findByRole('table', { name: 'verify by job' })
    expect(groupNames(table)).toEqual(['deploy-backends', 'hotfix'])
    expect(location().search).toContain('by=job')
    await waitFor(() => {
      const last = requests.filter((request) => request.path === breakdownPath).at(-1)
      expect(new URLSearchParams(last?.search).get('by')).toBe('job')
    })
    expect(screen.getByRole('region', { name: 'Time lost by job' })).toBeInTheDocument()
  })

  it('names a step that is not run per service "no service"', async () => {
    renderType('use=run-code')
    const table = await screen.findByRole('table', { name: 'run-code by service' })
    expect(within(table).getByRole('link', { name: 'no service' })).toBeInTheDocument()
    expect(within(table).getByRole('link', { name: 'no service' })).toHaveAttribute('href', expect.stringContaining('group='))
  })

  it('says when the step type did not run in the period', async () => {
    renderType('use=nothing')
    expect(await screen.findByText('This step type did not run in this period')).toBeInTheDocument()
  })

  it('never shows the old grouping under the new one while the toggle loads', async () => {
    const user = userEvent.setup()
    server.use(
      http.get(breakdownPath, async ({ request }) => {
        const by = new URL(request.url).searchParams.get('by') === 'job' ? 'job' : 'service'
        if (by === 'job') await delay(150)
        return HttpResponse.json(stepBreakdownFixture('verify', by))
      }),
    )
    renderType()
    await screen.findByRole('table', { name: 'verify by service' })
    await user.click(within(screen.getByRole('group', { name: 'Group by' })).getByRole('button', { name: 'By job' }))
    expect(screen.queryByRole('link', { name: 'backend-api' })).not.toBeInTheDocument()
    expect(await screen.findByRole('table', { name: 'verify by job' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'backend-api' })).not.toBeInTheDocument()
  })
})
