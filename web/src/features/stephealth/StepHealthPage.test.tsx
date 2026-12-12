import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'
import { renderApp } from '../../test/render'
import { requests, server } from '../../test/server'
import { stepHealthFixture } from '../../test/stepHealthFixtures'
import { chooseOption, optionLabels } from '../../test/select'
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
    await user.click(header.getByRole('button', { name: /^Failure rate/ }))
    expect(stepNames(steps)).toEqual(['verify', 'ecs-deploy', 'run-code'])
    await user.click(header.getByRole('button', { name: /^Failure rate/ }))
    expect(stepNames(steps)).toEqual(['run-code', 'ecs-deploy', 'verify'])
    await user.click(header.getByRole('button', { name: /^Service/ }))
    expect(stepNames(steps)).toEqual(['run-code', 'verify', 'ecs-deploy'])
    expect(header.getByRole('button', { name: /^Service/ })).toHaveTextContent('▲')
  })

  it('sorts empty values last both ways', async () => {
    const user = userEvent.setup()
    renderPage()
    const steps = await table()
    const header = within(steps)
    await user.click(header.getByRole('button', { name: /^Median/ }))
    expect(stepNames(steps)).toEqual(['ecs-deploy', 'verify', 'run-code'])
    await user.click(header.getByRole('button', { name: /^Median/ }))
    expect(stepNames(steps)).toEqual(['verify', 'ecs-deploy', 'run-code'])
  })

  it('marks the open row', async () => {
    const user = userEvent.setup()
    renderPage()
    const open = await screen.findByRole('button', { name: 'verify' })
    expect(open).toHaveAttribute('aria-expanded', 'false')
    await user.click(open)
    expect(screen.getByRole('button', { name: 'verify' })).toHaveAttribute('aria-expanded', 'true')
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

  it('drops the environment when the label changes', async () => {
    const user = userEvent.setup()
    const { location } = renderApp(<StepHealthPage />, { route: '/step-health?label=prod&environment=prod-01' })
    const group = await screen.findByRole('group', { name: 'Environment label' })
    await waitFor(() => expect(within(group).getAllByRole('button')).toHaveLength(4))
    await user.click(within(group).getByRole('button', { name: 'dev' }))
    await waitFor(() => {
      const last = requests.filter((request) => request.path === path).at(-1)
      expect(new URLSearchParams(last?.search).has('environment')).toBe(false)
    })
    expect(location().search).not.toContain('environment=')
  })

  it('offers only the environments of the chosen label', async () => {
    const user = userEvent.setup()
    renderApp(<StepHealthPage />, { route: '/step-health?label=prod' })
    const group = await screen.findByRole('group', { name: 'Environment label' })
    await waitFor(() => expect(within(group).getAllByRole('button')).toHaveLength(4))
    expect(await optionLabels(user, await screen.findByLabelText('Environment'))).toEqual(['All environments', 'prod-01'])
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
