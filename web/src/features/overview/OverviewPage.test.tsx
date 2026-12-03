import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { delay, http, HttpResponse } from 'msw'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Inventory, Overview, RunState, RunSummary } from '../../api/types'
import { overviewFixture } from '../../test/handlers'
import { renderApp } from '../../test/render'
import { delayNext, failNext, requests, server } from '../../test/server'
import { OverviewPage } from './OverviewPage'
import { Route, Routes } from 'react-router-dom'
import { chooseOption, selectedValue } from '../../test/select'

const path = '/api/v1/analytics/overview'

function answer(over: Partial<Overview>, days = 14) {
  server.use(http.get(path, () => HttpResponse.json({ ...overviewFixture(days), ...over })))
}

const zeroRuns: Partial<Overview> = {
  runs: 0,
  prev_runs: 0,
  success_rate: null,
  prev_success_rate: null,
  median_duration_seconds: null,
  prev_median_duration_seconds: null,
  waiting_approval: 0,
  oldest_waiting: null,
  days: overviewFixture(14).days.map((day) => ({ ...day, succeeded: 0, failed: 0, other: 0 })),
  top_failing: [],
  attention: [],
  environments: [],
}

function tile(label: string) {
  // A status pill in Job history can carry the same words as a tile label.
  return screen.getAllByText(label).map((element) => element.closest('.ui-tile')).find(Boolean) as HTMLElement
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-11-28T12:00:00Z') })
})
afterEach(() => {
  vi.useRealTimers()
})

describe('the overview tiles', () => {
  it('compares each number with the previous period', async () => {
    answer({ runs: 24, prev_runs: 6, success_rate: 0.8, prev_success_rate: 0.83, median_duration_seconds: 134, prev_median_duration_seconds: 150 })
    renderApp(<OverviewPage />)
    await screen.findByText('+18 vs the previous 14 days')
    expect(within(tile('Runs')).getByText('24')).toBeInTheDocument()
    expect(within(tile('Success rate')).getByText('80%')).toBeInTheDocument()
    expect(within(tile('Success rate')).getByText('3 points lower than the previous 14 days')).toBeInTheDocument()
    expect(within(tile('Median duration')).getByText('2m 14s')).toBeInTheDocument()
    expect(within(tile('Median duration')).getByText('16s faster than the previous 14 days')).toBeInTheDocument()
    expect(within(tile('Waiting for approval')).getByText('Oldest requested 2 hours ago')).toBeInTheDocument()
  })

  it('words the comparison the other way when the numbers went the other way', async () => {
    answer({ runs: 4, prev_runs: 10, success_rate: 0.9, prev_success_rate: 0.8, median_duration_seconds: 200, prev_median_duration_seconds: 150, waiting_approval: 0, oldest_waiting: null })
    renderApp(<OverviewPage />)
    await screen.findByText('6 fewer than the previous 14 days')
    expect(screen.getByText('10 points higher than the previous 14 days')).toBeInTheDocument()
    expect(screen.getByText('50s slower than the previous 14 days')).toBeInTheDocument()
    expect(screen.getByText('Nothing is waiting')).toBeInTheDocument()
  })

  it('says the number is the same when nothing changed', async () => {
    answer({ runs: 10, prev_runs: 10, success_rate: 0.8, prev_success_rate: 0.8, median_duration_seconds: 60, prev_median_duration_seconds: 60 })
    renderApp(<OverviewPage />)
    await screen.findAllByText('Same as the previous 14 days')
    expect(screen.getAllByText('Same as the previous 14 days')).toHaveLength(3)
  })

  it('says so when the previous period had no finished runs', async () => {
    answer({ prev_success_rate: null, prev_median_duration_seconds: null })
    renderApp(<OverviewPage />)
    expect(await screen.findAllByText('No finished runs in the previous 14 days')).not.toHaveLength(0)
  })

  it('names the period it was asked for in the comparisons', async () => {
    answer({ runs: 5, prev_runs: 2 }, 7)
    renderApp(<OverviewPage />, { route: '/?days=7' })
    expect(await screen.findByText('+3 vs the previous 7 days')).toBeInTheDocument()
  })
})

describe('a period with no runs', () => {
  it('shows empty states and never a made-up number', async () => {
    answer(zeroRuns)
    const { container } = renderApp(<OverviewPage />)
    await screen.findByText('Nothing needs attention')
    expect(within(tile('Runs')).getByText('No runs in this period')).toBeInTheDocument()
    expect(within(tile('Success rate')).getByText('No runs in this period')).toBeInTheDocument()
    expect(within(tile('Median duration')).getByText('No runs in this period')).toBeInTheDocument()
    expect(within(tile('Waiting for approval')).getByText('Nothing is waiting')).toBeInTheDocument()
    expect(screen.getByText('No failed deployments in this period')).toBeInTheDocument()
    const text = container.textContent ?? ''
    for (const bad of ['NaN', 'Infinity', 'undefined', 'null', '0%']) {
      expect(text).not.toContain(bad)
    }
  })
})

describe('the overview content', () => {
  it('shows runs per day with a readout and a table for assistive technology', async () => {
    renderApp(<OverviewPage />)
    expect(await screen.findByRole('table', { name: 'Runs per day' })).toBeInTheDocument()
    const first = overviewFixture(14).days[0]!
    expect(screen.getByRole('button', { name: new RegExp(`^${Number(first.date.slice(8))} November 2026: `) })).toBeInTheDocument()
  })

  it('lists the services that failed most in the bottom row and links each to its page', async () => {
    renderApp(<OverviewPage />)
    expect(await screen.findByRole('link', { name: 'billing-api' })).toHaveAttribute('href', '/services/billing-api')
    expect(screen.getByText('3 failures')).toBeInTheDocument()
    expect(screen.getByText('Health check failed')).toBeInTheDocument()
    const bottom = screen.getByRole('heading', { name: 'Running now' }).closest('.ov-row')!
    expect(within(bottom as HTMLElement).getByRole('heading', { name: 'Services that failed most' })).toBeInTheDocument()
  })

  it('puts Job history beside the Runs per day chart', async () => {
    renderApp(<OverviewPage />)
    await screen.findByRole('table', { name: 'Runs per day' })
    const top = screen.getByRole('heading', { name: 'Runs per day' }).closest('.ov-row') as HTMLElement
    expect(within(top).getByRole('heading', { name: 'Job history' })).toBeInTheDocument()
  })
})

describe('the filters', () => {
  it('starts with all environments and 14 days, without putting them in the address', async () => {
    const { location } = renderApp(<OverviewPage />)
    await screen.findByRole('table', { name: 'Runs per day' })
    expect(requests.find((r) => r.path === path)?.search).toBe('?days=14')
    expect(location().search).toBe('')
    expect(screen.getByRole('button', { name: 'All environments' })).toHaveAttribute('aria-pressed', 'true')
  })

  it('offers one option per label in the inventory and sends the choice in the request and the URL', async () => {
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    const { location } = renderApp(<OverviewPage />)
    const group = await screen.findByRole('group', { name: 'Environment label' })
    await waitFor(() => expect(within(group).getAllByRole('button')).toHaveLength(4))
    expect(within(group).getAllByRole('button').map((b) => b.textContent)).toEqual(['All environments', 'dev', 'preprod', 'prod'])
    await user.click(within(group).getByRole('button', { name: 'prod' }))
    await waitFor(() => expect(requests.some((r) => r.path === path && r.search.includes('label=prod'))).toBe(true))
    expect(location().search).toContain('label=prod')
  })

  it('sends the period in the request and the URL', async () => {
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    const { location } = renderApp(<OverviewPage />)
    await chooseOption(user, await screen.findByLabelText('Period'), '30')
    await waitFor(() => expect(requests.some((r) => r.path === path && r.search.includes('days=30'))).toBe(true))
    expect(location().search).toContain('days=30')
  })

  it('reads both filters from the address', async () => {
    renderApp(<OverviewPage />, { route: '/?label=preprod&days=7' })
    await screen.findByRole('table', { name: 'Runs per day' })
    const seen = requests.find((r) => r.path === path)!
    expect(seen.search).toContain('label=preprod')
    expect(seen.search).toContain('days=7')
    expect(selectedValue(screen.getByLabelText('Period'))).toBe('7')
  })
})

describe('changing the filters while the answer is on its way', () => {
  it('comparison text matches the data shown while a new period loads', async () => {
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    const { container } = renderApp(<OverviewPage />)
    await screen.findByText(/vs the previous 14 days/)
    delayNext('GET', path, 300)
    await chooseOption(user, screen.getByLabelText('Period'), '30')
    // The 14-day numbers are still on screen: they must not claim to be compared with 30 days.
    expect(screen.queryByText(/previous 30 days/)).not.toBeInTheDocument()
    expect(screen.getByText(/vs the previous 14 days/)).toBeInTheDocument()
    expect(container.querySelector('[aria-busy="true"]')).not.toBeNull()
    expect(await screen.findByText(/vs the previous 30 days/, undefined, { timeout: 2000 })).toBeInTheDocument()
    expect(container.querySelector('[aria-busy="true"]')).toBeNull()
  })
})

describe('loading and failing', () => {
  it('shows a loading state first', async () => {
    delayNext('GET', path, 50)
    renderApp(<OverviewPage />)
    expect(screen.getByRole('status')).toBeInTheDocument()
    await screen.findByRole('table', { name: 'Runs per day' }, { timeout: 2000 })
  })

  it('shows the error with a retry that loads the page', async () => {
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    failNext('GET', path, 500, 'internal', 'The overview could not be read')
    renderApp(<OverviewPage />)
    expect(await screen.findByRole('alert')).toHaveTextContent('The overview could not be read')
    await user.click(screen.getByRole('button', { name: 'Try again' }))
    expect(await screen.findByRole('table', { name: 'Runs per day' })).toBeInTheDocument()
  })
})

const minute = 60_000
const now = Date.parse('2026-11-28T12:00:00Z')
const ago = (ms: number) => new Date(now - ms).toISOString()

let nextRunId = 500
function run(over: Partial<RunSummary> & { state: RunState }): RunSummary {
  const id = over.id ?? nextRunId++
  return {
    id,
    kind: 'deploy',
    job_source_id: 1,
    job_id: 'deploy-backend',
    environment: 'prod-01',
    label: 'prod',
    wait_reason: '',
    end_reason: '',
    manifest_id: '',
    requested_by: 1,
    via: 'web',
    created_at: ago(40 * minute),
    state_changed_at: ago(minute),
    started_at: ago(5 * minute),
    finished_at: null,
    job_name: 'Backend and microservices',
    requested_by_name: 'Dana',
    services: [],
    summary: { counts: {} as RunSummary['summary']['counts'], failures: [] },
    ...over,
  }
}

function answerRuns(rows: () => RunSummary[]) {
  server.use(
    http.get('/api/v1/runs', ({ request }) => {
      const params = new URL(request.url).searchParams
      const wanted = params.getAll('state')
      const before = Number(params.get('before') ?? Infinity)
      const limit = Math.min(Number(params.get('limit') ?? 50), 100)
      const runs = rows()
        .filter((r) => wanted.length === 0 || wanted.includes(r.state))
        .filter((r) => r.id < before)
        .sort((a, b) => b.id - a.id)
        .slice(0, limit)
      return HttpResponse.json({ runs, next_before: runs.length === limit ? runs[runs.length - 1]!.id : null })
    }),
  )
}

function panel(name: string) {
  return screen.getByRole('heading', { name }).closest('.ui-card') as HTMLElement
}

function renderWithJob(route = '/') {
  return renderApp(
    <Routes>
      <Route path="/" element={<OverviewPage />} />
      <Route path="/jobs/:id" element={<p>job page</p>} />
      <Route path="/runs/:id" element={<p>run page</p>} />
    </Routes>,
    { route },
  )
}

describe('running now', () => {
  it('lists only running and cancelling runs with environment, label, job and the time they have run', async () => {
    answerRuns(() => [
      run({ id: 1, state: 'running', started_at: ago(5 * minute + 3000) }),
      run({ id: 2, state: 'cancelling', environment: 'hetzner-01', label: 'dev', job_name: 'Billing', job_source_id: 2, started_at: ago(9 * minute) }),
      run({ id: 3, state: 'queued' }),
      run({ id: 4, state: 'succeeded', finished_at: ago(minute) }),
    ])
    renderWithJob()
    const table = within(await screen.findByRole('table', { name: 'Running now' }))
    const rows = table.getAllByRole('row').slice(1)
    expect(rows).toHaveLength(2)
    expect(rows[0]).toHaveTextContent('prod-01')
    expect(rows[0]).toHaveTextContent('prod')
    expect(rows[0]).toHaveTextContent('Backend and microservices')
    expect(rows[0]).toHaveTextContent('5m 3s')
    expect(rows[1]).toHaveTextContent('hetzner-01')
  })

  it('counts the running time up every second', async () => {
    answerRuns(() => [run({ id: 1, state: 'running', started_at: ago(10 * 1000) })])
    renderWithJob()
    await screen.findByText('10s')
    vi.setSystemTime(now + 3000)
    expect(await screen.findByText('13s', undefined, { timeout: 3000 })).toBeInTheDocument()
  })

  it('drops a run from the list on the next refresh once it is no longer running', async () => {
    let rows = [run({ id: 1, state: 'running' })]
    answerRuns(() => rows)
    renderWithJob()
    await screen.findByRole('table', { name: 'Running now' })
    rows = [run({ id: 1, state: 'succeeded', finished_at: ago(1000) })]
    await waitFor(() => expect(screen.getByText('Nothing is running right now')).toBeInTheDocument(), { timeout: 8000 })
  }, 15000)

  it('sends you to the job page when you click the row', async () => {
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    answerRuns(() => [run({ id: 1, state: 'running', job_source_id: 7 })])
    const { location } = renderWithJob()
    await user.click(await within(await screen.findByRole('table', { name: 'Running now' })).findByRole('link', { name: /Backend and microservices/ }))
    expect(location().pathname).toBe('/jobs/deploy-backend')
  })

  it('shows only the runs of the chosen label', async () => {
    answerRuns(() => [
      run({ id: 1, state: 'running', label: 'prod', environment: 'prod-01' }),
      run({ id: 2, state: 'running', label: 'dev', environment: 'hetzner-01' }),
    ])
    renderWithJob('/?label=dev')
    const table = within(await screen.findByRole('table', { name: 'Running now' }))
    expect(table.getAllByRole('row')).toHaveLength(2)
    expect(table.getByText('hetzner-01')).toBeInTheDocument()
    expect(table.queryByText('prod-01')).not.toBeInTheDocument()
  })
})

describe('needs attention', () => {
  const rowsOf = async () => within(await screen.findByRole('table', { name: 'Needs attention' })).getAllByRole('row').slice(1)

  it('shows a failed run from 10 minutes ago with what failed and links it to the job', async () => {
    answerRuns(() => [
      run({
        id: 41,
        state: 'failed',
        finished_at: ago(10 * minute),
        summary: {
          counts: {} as RunSummary['summary']['counts'],
          failures: [{ leg_id: 1, service: 'billing-api', step: 'deploy', kind: 'step', state: 'failed', short: 'did not become healthy', detail: '' }],
        },
      }),
    ])
    renderWithJob()
    const rows = await rowsOf()
    expect(rows).toHaveLength(1)
    expect(rows[0]).toHaveTextContent('Failed')
    expect(rows[0]).toHaveTextContent('billing-api')
    expect(rows[0]).toHaveTextContent('did not become healthy')
    expect(rows[0]).toHaveTextContent('10 minutes ago')
    expect(within(rows[0]!).getByRole('link', { name: '#41' })).toHaveAttribute('href', '/runs/41')
    expect(within(rows[0]!).getByRole('link', { name: 'Backend and microservices in prod-01' })).toHaveAttribute('href', '/jobs/deploy-backend')
  })

  it('finds a failed run that sits on the second page of the list', async () => {
    const busy = Array.from({ length: 100 }, (_, i) => run({ id: 200 + i, state: 'succeeded', environment: 'other-env', finished_at: ago(minute) }))
    answerRuns(() => [run({ id: 41, state: 'failed', finished_at: ago(10 * minute) }), ...busy])
    renderWithJob()
    expect(await rowsOf()).toHaveLength(1)
  })

  it('pages through every running run, not only the first page', async () => {
    const many = Array.from({ length: 101 }, (_, i) => run({ id: 300 + i, state: 'running' }))
    answerRuns(() => many)
    renderWithJob()
    const table = within(await screen.findByRole('table', { name: 'Running now' }))
    expect(table.getAllByRole('row')).toHaveLength(102)
  })

  it('shows the error state in each panel when the runs list cannot be read', async () => {
    server.use(http.get('/api/v1/runs', () => HttpResponse.json({ error: { code: 'internal', message: 'The runs could not be read' } }, { status: 500 })))
    renderWithJob()
    await waitFor(() => expect(screen.getAllByText('The runs could not be read')).toHaveLength(2))
    expect(screen.queryByText('Nothing needs attention')).not.toBeInTheDocument()
    expect(screen.queryByText('Nothing is running right now')).not.toBeInTheDocument()
  })

  it('shows a loading state, never the empty text, while the runs are on their way', async () => {
    server.use(
      http.get('/api/v1/runs', async () => {
        await delay(300)
        return HttpResponse.json({ runs: [], next_before: null })
      }),
    )
    renderWithJob()
    await screen.findByRole('heading', { name: 'Needs attention' })
    expect(screen.queryByText('Nothing needs attention')).not.toBeInTheDocument()
    expect(await screen.findByText('Nothing needs attention', undefined, { timeout: 3000 })).toBeInTheDocument()
  })

  it('leaves out a run that ended 31 minutes ago', async () => {
    answerRuns(() => [run({ id: 41, state: 'failed', finished_at: ago(31 * minute) })])
    renderWithJob()
    expect(await screen.findByText('Nothing needs attention')).toBeInTheDocument()
  })

  it('removes a failed run once a later run of the same job in the same environment succeeded', async () => {
    answerRuns(() => [
      run({ id: 41, state: 'failed', finished_at: ago(10 * minute) }),
      run({ id: 42, state: 'succeeded', finished_at: ago(2 * minute) }),
    ])
    renderWithJob()
    expect(await screen.findByText('Nothing needs attention')).toBeInTheDocument()
  })

  it('keeps it when the later success is in another environment or another job', async () => {
    answerRuns(() => [
      run({ id: 41, state: 'failed', finished_at: ago(10 * minute) }),
      run({ id: 42, state: 'succeeded', environment: 'hetzner-01', finished_at: ago(2 * minute) }),
      run({ id: 43, state: 'succeeded', job_source_id: 2, finished_at: ago(2 * minute) }),
      run({ id: 40, state: 'succeeded', finished_at: ago(20 * minute) }),
    ])
    renderWithJob()
    expect(await rowsOf()).toHaveLength(1)
  })

  it('shows partially succeeded, cancelled and needs reconciliation runs', async () => {
    answerRuns(() => [
      run({ id: 51, state: 'partially_succeeded', environment: 'e1', finished_at: ago(5 * minute) }),
      run({ id: 52, state: 'cancelled', environment: 'e2', end_reason: "cancelled at a person's request", finished_at: ago(6 * minute) }),
      run({ id: 53, state: 'needs_reconciliation', environment: 'e3', state_changed_at: ago(7 * minute) }),
    ])
    renderWithJob()
    const rows = await rowsOf()
    expect(rows).toHaveLength(3)
    expect(rows[1]).toHaveTextContent("Cancelled: cancelled at a person's request")
    expect(rows[2]).toHaveTextContent('Outcome not confirmed')
  })

  it('drops a row when it passes 30 minutes, without a reload', async () => {
    answerRuns(() => [run({ id: 41, state: 'failed', finished_at: ago(29 * minute + 30_000) })])
    renderWithJob()
    expect(await rowsOf()).toHaveLength(1)
    vi.setSystemTime(now + minute)
    expect(await screen.findByText('Nothing needs attention', undefined, { timeout: 3000 })).toBeInTheDocument()
  })

  it('shows only the runs of the chosen label', async () => {
    answerRuns(() => [
      run({ id: 41, state: 'failed', label: 'prod', environment: 'prod-01', finished_at: ago(minute) }),
      run({ id: 42, state: 'failed', label: 'dev', environment: 'hetzner-01', finished_at: ago(minute) }),
    ])
    renderWithJob('/?label=dev')
    const rows = await rowsOf()
    expect(rows).toHaveLength(1)
    expect(rows[0]).toHaveTextContent('hetzner-01')
  })
})

describe('job history', () => {
  const historyRows = async () => within(await screen.findByRole('table', { name: 'Job history' })).getAllByRole('row').slice(1)

  it('shows at most the 30 newest runs of any state, newest first', async () => {
    const states: RunState[] = ['succeeded', 'failed', 'running', 'cancelled', 'queued']
    answerRuns(() =>
      Array.from({ length: 40 }, (_, i) =>
        run({ id: 600 + i, state: states[i % states.length]!, environment: `env-${i}`, started_at: ago((40 - i) * minute), finished_at: ago((40 - i) * minute) }),
      ),
    )
    renderWithJob()
    const rows = await historyRows()
    expect(rows).toHaveLength(30)
    expect(rows[0]).toHaveTextContent('env-39')
    expect(rows[29]).toHaveTextContent('env-10')
    expect(rows[0]).toHaveTextContent('#639')
  })

  it('shows only the runs of the chosen label', async () => {
    answerRuns(() => [
      run({ id: 1, state: 'succeeded', label: 'prod', environment: 'prod-01' }),
      run({ id: 2, state: 'failed', label: 'dev', environment: 'hetzner-01' }),
    ])
    renderWithJob('/?label=dev')
    const rows = await historyRows()
    expect(rows).toHaveLength(1)
    expect(rows[0]).toHaveTextContent('hetzner-01')
  })

  it('links the row to the job page with the job and environment as its name', async () => {
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    answerRuns(() => [run({ id: 1, state: 'succeeded', job_source_id: 9 })])
    const { location } = renderWithJob()
    const rows = await historyRows()
    expect(within(rows[0]!).getByRole('link', { name: '#1' })).toHaveAttribute('href', '/runs/1')
    await user.click(within(rows[0]!).getByRole('link', { name: 'Backend and microservices in prod-01' }))
    expect(location().pathname).toBe('/jobs/deploy-backend')
  })

  it('says so when there are no runs', async () => {
    answerRuns(() => [])
    renderWithJob()
    expect(await screen.findByText('No runs yet')).toBeInTheDocument()
  })
})

describe('the overview layout and labels', () => {
  it('no longer has an Environments panel', async () => {
    renderWithJob()
    await screen.findByRole('table', { name: 'Runs per day' })
    expect(screen.queryByRole('heading', { name: 'Environments' })).not.toBeInTheDocument()
    expect(screen.queryByRole('table', { name: 'Environments' })).not.toBeInTheDocument()
    expect(panel('Running now')).toBeInTheDocument()
  })

  it('offers all environments, dev and prod when the inventory has those labels', async () => {
    server.use(
      http.get('/api/v1/inventory', () =>
        HttpResponse.json({ environments: [{ environment: 'a', label: 'dev' }, { environment: 'b', label: 'prod' }, { environment: 'c', label: 'prod' }], services: [] }),
      ),
    )
    renderWithJob()
    const group = await screen.findByRole('group', { name: 'Environment label' })
    await waitFor(() => expect(within(group).getAllByRole('button')).toHaveLength(3))
    expect(within(group).getAllByRole('button').map((b) => b.textContent)).toEqual(['All environments', 'dev', 'prod'])
  })

  it('offers only All environments when the inventory has none', async () => {
    server.use(http.get('/api/v1/inventory', () => HttpResponse.json({ environments: [], services: [] } as Partial<Inventory>)))
    renderWithJob()
    const group = await screen.findByRole('group', { name: 'Environment label' })
    await screen.findByRole('table', { name: 'Runs per day' })
    expect(within(group).getAllByRole('button').map((b) => b.textContent)).toEqual(['All environments'])
  })
})
