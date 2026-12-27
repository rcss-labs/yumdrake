import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it, vi } from 'vitest'
import { renderApp } from '../../test/render'
import { tile } from '../../test/tile'
import { requests, server } from '../../test/server'
import { stepRuns, stepRunsFixture } from '../../test/stepHealthFixtures'
import { formatDuration } from '../../ui'
import { StepHealthPage } from './StepHealthPage'

const runsPath = '/api/v1/analytics/step-health/runs'

function renderRuns(search = 'use=verify&by=service&group=backend-api') {
  return renderApp(<StepHealthPage />, { route: `/step-health?${search}` })
}

async function runsTable() {
  return screen.findByRole('table', { name: 'Runs' })
}

function rowOfRun(runId: number): HTMLElement {
  return within(screen.getByRole('table', { name: 'Runs' })).getByRole('link', { name: `#${runId}` }).closest('tr') as HTMLElement
}

describe('one step type on one service', () => {
  it('has no filter bar above a list with nothing in it', async () => {
    server.use(
      http.get(runsPath, () => {
        const fixture = stepRunsFixture('verify')
        const passed = fixture.runs.filter((item) => item.outcome === 'passed')
        return HttpResponse.json({ ...fixture, runs: passed })
      }),
    )
    renderRuns('use=verify&by=service&group=backend-api&show=problems')
    expect(await screen.findByText('No failures or retries in this period')).toBeInTheDocument()
    expect(screen.queryByRole('group', { name: 'Filter and sort' })).not.toBeInTheDocument()
  })

  it('filters the runs by outcome and sorts them from the bar', async () => {
    const user = userEvent.setup()
    renderRuns()
    const table = await runsTable()
    const ids = () => within(table).getAllByRole('row').slice(1).map((row) => within(row).getAllByRole('cell')[0]?.textContent)
    const all = ids()
    await user.click(within(screen.getByRole('group', { name: 'Filter and sort' })).getByRole('button', { name: 'Outcome' }))
    await user.click(within(screen.getByRole('dialog', { name: 'Outcome' })).getByRole('checkbox', { name: /^Failed/ }))
    await user.keyboard('{Escape}')
    expect(ids().length).toBeLessThan(all.length)
    expect(screen.getByRole('status')).toHaveTextContent(/of \d+ runs/)
    await user.click(screen.getByRole('button', { name: 'Reset' }))
    // The first click sorts the highest run first, which is the default order too; the second reverses it.
    await user.click(within(table).getByRole('button', { name: 'Run' }))
    await user.click(within(table).getByRole('button', { name: 'Run' }))
    expect(ids()).not.toEqual(all)
    expect(ids()).toEqual([...all].sort((a, b) => a!.localeCompare(b!, undefined, { numeric: true })))
  })

  it('has a breadcrumb through the step type and a title naming the service', async () => {
    renderRuns('use=verify&by=service&group=backend-api&days=7')
    await runsTable()
    expect(screen.getByRole('heading', { level: 1, name: /verify on backend-api/ })).toBeInTheDocument()
    const crumbs = screen.getByRole('navigation', { name: 'Breadcrumb' })
    expect(within(crumbs).getByRole('link', { name: 'Step health' })).toHaveAttribute('href', '/step-health?days=7')
    const type = new URL(within(crumbs).getByRole('link', { name: 'verify' }).getAttribute('href')!, 'http://x')
    expect(type.searchParams.get('use')).toBe('verify')
    expect(type.searchParams.has('group')).toBe(false)
    expect(within(crumbs).getByText('service backend-api')).toBeInTheDocument()
  })

  it('asks the server for the runs of the service with the filters', async () => {
    renderRuns('use=verify&by=service&group=backend-api&label=prod&days=7')
    await runsTable()
    const query = new URLSearchParams(requests.filter((request) => request.path === runsPath).at(-1)!.search)
    expect(query.get('use')).toBe('verify')
    expect(query.get('service')).toBe('backend-api')
    expect(query.has('job')).toBe(false)
    expect(query.get('label')).toBe('prod')
    expect(query.get('days')).toBe('7')
  })

  it('shows runs, failures, passes on retry and the median duration', async () => {
    renderRuns()
    await runsTable()
    expect(within(tile('Runs')).getByText('8')).toBeInTheDocument()
    expect(within(tile('Failed')).getByText('4')).toBeInTheDocument()
    expect(within(tile('Failed')).getByText('50.0% of runs')).toBeInTheDocument()
    expect(within(tile('Passed on retry')).getByText('1')).toBeInTheDocument()
    expect(within(tile('Median duration')).getByText(formatDuration(90_000))).toBeInTheDocument()
    expect(within(tile('Median duration')).getByText(`p90 ${formatDuration(150_000)}`)).toBeInTheDocument()
  })

  it('charts the durations of the last runs by outcome and counts the outcomes', async () => {
    renderRuns()
    await runsTable()
    const chart = screen.getByRole('group', { name: 'Duration of the last 8 runs' })
    expect(within(chart).getByRole('button', { name: /^#812 · /, hidden: true })).toBeInTheDocument()
    const outcomes = screen.getByRole('region', { name: 'Outcomes' })
    expect(within(outcomes).getByText('Passed').parentElement).toHaveTextContent('3')
    expect(within(outcomes).getByText('Passed on retry').parentElement).toHaveTextContent('1')
    expect(within(outcomes).getByText('Failed').parentElement).toHaveTextContent('4')
  })

  it('lists every run, passing ones too, with the job, outcome and duration', async () => {
    renderRuns()
    const table = await runsTable()
    expect(within(table).getAllByRole('row')).toHaveLength(9)
    expect(within(table).getByRole('link', { name: '#820' })).toHaveAttribute('href', '/runs/820')
    const passed = within(rowOfRun(820)).getAllByRole('cell')
    expect(passed.map((cell) => cell.textContent).filter((_, index) => [0, 1, 2, 4, 5, 6].includes(index))).toEqual([
      '#820',
      'deploy-backends',
      'prod-eu',
      formatDuration(88_000),
      '1',
      'Passed',
    ])
    expect(within(rowOfRun(760)).getAllByRole('cell')[4]).toHaveTextContent('—')
    expect(within(table).getByRole('columnheader', { name: 'Job' })).toBeInTheDocument()
  })

  it('words what the failure and the next attempt were', async () => {
    renderRuns()
    await runsTable()
    const detail = (runId: number) => within(rowOfRun(runId)).getAllByRole('cell')[7]!

    expect(detail(812).textContent).toBe('health check timed out · Passed on re-run #813')
    expect(within(detail(812)).getByRole('link', { name: '#813' })).toHaveAttribute('href', '/runs/813')
    expect(within(rowOfRun(805)).getByText('Passed on try 2')).toBeInTheDocument()
    expect(within(rowOfRun(805)).getByText('Passed on retry')).toBeInTheDocument()
    expect(detail(790).textContent).toBe('HTTP 502 · Failed again in #791')
    expect(within(detail(790)).getByRole('link', { name: '#791' })).toHaveAttribute('href', '/runs/791')
    expect(detail(770).textContent).toBe('HTTP 500 · Re-run after a change: #772')
    expect(detail(760).textContent).toBe('HTTP 500 · No re-run yet')
    expect(detail(820).textContent).toBe('')
  })

  it('can show only the failures and retries, kept in the URL', async () => {
    const user = userEvent.setup()
    const { location } = renderRuns()
    const table = await runsTable()
    const toggle = screen.getByRole('group', { name: 'Show' })
    expect(within(toggle).getByRole('button', { name: 'All runs' })).toHaveAttribute('aria-pressed', 'true')
    await user.click(within(toggle).getByRole('button', { name: 'Failures and retries only' }))
    expect(within(table).getAllByRole('row')).toHaveLength(6)
    expect(within(table).queryByRole('link', { name: '#820' })).not.toBeInTheDocument()
    expect(location().search).toContain('show=problems')
    await user.click(within(toggle).getByRole('button', { name: 'All runs' }))
    expect(within(table).getAllByRole('row')).toHaveLength(9)
    expect(location().search).not.toContain('show=')
  })

  it('works by job: the table names the service and the server is asked for the job', async () => {
    renderRuns('use=verify&by=job&group=deploy-backends')
    const table = await runsTable()
    expect(within(table).getByRole('columnheader', { name: 'Service' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { level: 1, name: /verify on deploy-backends/ })).toBeInTheDocument()
    expect(within(screen.getByRole('navigation', { name: 'Breadcrumb' })).getByText('job deploy-backends')).toBeInTheDocument()
    const query = new URLSearchParams(requests.filter((request) => request.path === runsPath).at(-1)!.search)
    expect(query.get('job')).toBe('deploy-backends')
    expect(query.has('service')).toBe(false)
    expect(within(rowOfRun(820)).getByText('backend-api')).toBeInTheDocument()
  })

  it('asks for the step with no service as an empty service', async () => {
    renderRuns('use=run-code&by=service&group=')
    expect(await screen.findByRole('heading', { level: 1, name: /run-code \(no service\)/ })).toBeInTheDocument()
    await waitFor(() => expect(requests.some((request) => request.path === runsPath)).toBe(true))
    const query = new URLSearchParams(requests.filter((request) => request.path === runsPath).at(-1)!.search)
    expect(query.has('service')).toBe(true)
    expect(query.get('service')).toBe('')
    expect(await screen.findByText('No runs of this step in the period')).toBeInTheDocument()
  })

  it('says how many of the runs are listed when the list is cut', async () => {
    server.use(
      http.get(runsPath, () => {
        const fixture = stepRunsFixture('verify')
        return HttpResponse.json({ ...fixture, summary: { ...fixture.summary, runs: 600 } })
      }),
    )
    renderRuns()
    expect(await screen.findByText('Showing the newest 8 of 600 runs')).toBeInTheDocument()
  })

  it('tells apart two services of one job that ran the same step the same way', async () => {
    const error = vi.spyOn(console, 'error').mockImplementation(() => {})
    const twin = (service: string) => ({ ...stepRuns[0]!, run_id: 900, service })
    server.use(
      http.get(runsPath, () => {
        const fixture = stepRunsFixture('verify')
        return HttpResponse.json({ ...fixture, summary: { ...fixture.summary, runs: 2 }, runs: [twin('api'), twin('web')] })
      }),
    )
    renderRuns('use=verify&by=job&group=deploy-backends')
    const table = await runsTable()
    expect(within(table).getAllByRole('row')).toHaveLength(3)
    const chart = screen.getByRole('group', { name: 'Duration of the last 2 runs' })
    expect(within(chart).getAllByRole('button', { hidden: true })).toHaveLength(2)
    expect(within(chart).getByRole('button', { name: /^#900 · api · /, hidden: true })).toBeInTheDocument()
    expect(within(chart).getByRole('button', { name: /^#900 · web · /, hidden: true })).toBeInTheDocument()
    const keyWarnings = error.mock.calls.filter((call) => String(call[0]).includes('same key'))
    error.mockRestore()
    expect(keyWarnings).toEqual([])
  })

  it('tags the step flaky when the server says so, even if no run passed on a later try', async () => {
    server.use(
      http.get(runsPath, () => {
        const fixture = stepRunsFixture('verify')
        return HttpResponse.json({ ...fixture, summary: { ...fixture.summary, passed_on_retry: 0, flaky: true } })
      }),
    )
    renderRuns()
    await runsTable()
    expect(within(screen.getByRole('heading', { level: 1 })).getByText('Flaky')).toBeInTheDocument()
  })
})
