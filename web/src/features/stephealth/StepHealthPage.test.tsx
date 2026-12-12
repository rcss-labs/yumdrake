import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'
import { renderApp } from '../../test/render'
import { requests, server } from '../../test/server'
import { stepHealthFixture } from '../../test/stepHealthFixtures'
import { chooseOption } from '../../test/select'
import { formatDuration } from '../../ui'
import { StepHealthPage } from './StepHealthPage'

const path = '/api/v1/analytics/step-health'

function renderPage() {
  return renderApp(<StepHealthPage />, { route: '/step-health' })
}

async function table() {
  return screen.findByRole('table', { name: 'Step health' })
}

function dataRows(tableElement: HTMLElement): HTMLElement[] {
  return within(tableElement).getAllByRole('row').slice(1)
}

function stepNames(tableElement: HTMLElement) {
  return dataRows(tableElement).map((row) => row.querySelector('.sh-open')?.textContent)
}

describe('the step health table', () => {
  it('lists the rows by time lost with a flaky badge on the flaky one', async () => {
    renderPage()
    const steps = await table()
    const rows = dataRows(steps)
    expect(stepNames(steps)).toEqual(['verify', 'ecs-deploy', 'run-code'])
    expect(within(steps).getAllByText('Flaky')).toHaveLength(1)
    expect(within(rows[0]!).getByText('Flaky')).toBeInTheDocument()
  })

  it('shows rates, durations and empty values', async () => {
    renderPage()
    const steps = await table()
    const [verify, , runCode] = dataRows(steps)
    expect(within(verify!).getByText('20%')).toBeInTheDocument()
    expect(within(verify!).getByText('83% of 6')).toBeInTheDocument()
    expect(within(verify!).getByText(formatDuration(95_000))).toBeInTheDocument()
    expect(within(runCode!).getAllByText('—')).toHaveLength(3)
    expect(within(runCode!).getByText('no service')).toBeInTheDocument()
  })

  it('sorts by a column and flips the direction', async () => {
    const user = userEvent.setup()
    renderPage()
    const steps = await table()
    const header = within(steps)
    await user.click(header.getByRole('button', { name: 'Sort by Failure rate' }))
    expect(stepNames(steps)).toEqual(['verify', 'ecs-deploy', 'run-code'])
    await user.click(header.getByRole('button', { name: 'Sort by Failure rate' }))
    expect(stepNames(steps)).toEqual(['run-code', 'ecs-deploy', 'verify'])
    await user.click(header.getByRole('button', { name: 'Sort by Service' }))
    expect(stepNames(steps)).toEqual(['run-code', 'verify', 'ecs-deploy'])
    expect(header.getByRole('button', { name: 'Sort by Service' })).toHaveTextContent('▲')
  })

  it('shows an empty state with no rows', async () => {
    server.use(http.get(path, () => HttpResponse.json({ ...stepHealthFixture(), steps: [] })))
    renderPage()
    expect(await screen.findByText('No steps ran in this period')).toBeInTheDocument()
  })
})

describe('the filters', () => {
  it('sends the filters to the server and keeps them in the URL', async () => {
    const user = userEvent.setup()
    const { location } = renderPage()
    const group = await screen.findByRole('group', { name: 'Environment label' })
    await waitFor(() => expect(within(group).getAllByRole('button')).toHaveLength(4))
    await user.click(within(group).getByRole('button', { name: 'prod' }))
    await chooseOption(user, await screen.findByLabelText('Environment'), 'prod-01')
    await chooseOption(user, screen.getByLabelText('Period'), '7')
    await waitFor(() => {
      const last = requests.filter((request) => request.path === path).at(-1)
      const query = new URLSearchParams(last?.search)
      expect(query.get('label')).toBe('prod')
      expect(query.get('environment')).toBe('prod-01')
      expect(query.get('days')).toBe('7')
    })
    expect(location().search).toContain('label=prod')
    expect(location().search).toContain('environment=prod-01')
    expect(location().search).toContain('days=7')
  })
})

describe('the failing runs of a row', () => {
  it('opens and closes the failing runs of a row', async () => {
    const user = userEvent.setup()
    renderPage()
    await user.click(await screen.findByRole('button', { name: 'verify' }))
    expect(await screen.findByRole('region', { name: /Recent failing runs/ })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'verify' }))
    await waitFor(() => expect(screen.queryByRole('region', { name: /Recent failing runs/ })).not.toBeInTheDocument())
  })
})
