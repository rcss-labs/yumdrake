import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'
import { renderApp } from '../../test/render'
import { tile } from '../../test/tile'
import { requests, server } from '../../test/server'
import { stepTypesFixture } from '../../test/stepHealthFixtures'
import { chooseOption, optionLabels } from '../../test/select'
import { formatDuration } from '../../ui'
import { StepHealthPage } from './StepHealthPage'

const path = '/api/v1/analytics/step-health/types'

function renderPage(route = '/step-health') {
  return renderApp(<StepHealthPage />, { route })
}

async function table() {
  return screen.findByRole('table', { name: 'Step types' })
}

function dataRows(tableElement: HTMLElement): HTMLElement[] {
  return within(tableElement).getAllByRole('row').slice(1)
}

function stepNames(tableElement: HTMLElement) {
  return dataRows(tableElement).map((row) => within(row).getAllByRole('link')[0]?.textContent)
}

describe('the step types landing level', () => {
  it('shows the totals of the period in four tiles', async () => {
    renderPage()
    await table()
    expect(within(tile('Step attempts')).getByText('82')).toBeInTheDocument()
    expect(within(tile('Step attempts')).getByText('3 step types')).toBeInTheDocument()
    expect(within(tile('Failure rate')).getByText('13.4%')).toBeInTheDocument()
    expect(within(tile('Failure rate')).getByText('11 failed attempts')).toBeInTheDocument()
    expect(within(tile('Flaky step types')).getByText('1')).toBeInTheDocument()
    expect(within(tile('Flaky step types')).getByText('63% of retries passed unchanged')).toBeInTheDocument()
    expect(within(tile('Time lost')).getByText(formatDuration(2_760_000))).toBeInTheDocument()
  })

  it('charts the failures per day with a text equivalent', async () => {
    renderPage()
    await table()
    const chart = screen.getByRole('group', { name: 'Failures per day' })
    expect(within(chart).getByText('14 days: 6 failed, 5 passed on retry')).toBeInTheDocument()
    expect(within(chart).getByRole('table', { name: 'Failures per day' })).toBeInTheDocument()
  })

  it('ranks the step types that lost the most time, each a link', async () => {
    renderPage('/step-health?label=prod')
    await table()
    const rank = screen.getByRole('region', { name: 'Where time is lost' })
    const links = within(rank).getAllByRole('link')
    expect(links.map((link) => link.textContent)).toEqual(['verify', 'ecs-deploy'])
    const target = new URL(links[0]!.getAttribute('href')!, 'http://x')
    expect(target.pathname).toBe('/step-health')
    expect(target.searchParams.get('use')).toBe('verify')
    expect(target.searchParams.get('label')).toBe('prod')
  })

  it('has one row per step type with a flaky tag on the flaky one', async () => {
    renderPage()
    const steps = await table()
    const rows = dataRows(steps)
    expect(stepNames(steps)).toEqual(['verify', 'ecs-deploy', 'run-code'])
    expect(within(steps).getAllByText('Flaky')).toHaveLength(1)
    expect(within(rows[0]!).getByText('Flaky')).toBeInTheDocument()
  })

  it('shows who uses the step, rates, durations and empty values', async () => {
    renderPage()
    const steps = await table()
    const [verify, ecs, runCode] = dataRows(steps)
    expect(within(verify!).getByText('2 services · 3 jobs')).toBeInTheDocument()
    expect(within(verify!).getByText('20.0%')).toBeInTheDocument()
    expect(within(verify!).getByText('83% of 6')).toBeInTheDocument()
    expect(within(verify!).getByText(`${formatDuration(95_000)} · ${formatDuration(240_000)}`)).toBeInTheDocument()
    expect(within(verify!).getByText(formatDuration(1_860_000))).toBeInTheDocument()
    expect(within(ecs!).getByText('1 service · 1 job')).toBeInTheDocument()
    expect(within(runCode!).getByText('no service · 2 jobs')).toBeInTheDocument()
    expect(within(runCode!).getAllByText('—')).toHaveLength(2)
  })

  it('draws a failures-per-day sparkline for each row', async () => {
    renderPage()
    const steps = await table()
    const [verify, , runCode] = dataRows(steps)
    expect(within(verify!).getByRole('img', { name: '8 failures over 14 days' })).toBeInTheDocument()
    expect(within(runCode!).getByRole('img', { name: '0 failures over 14 days' })).toBeInTheDocument()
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
    await user.click(header.getByRole('button', { name: /^Step type/ }))
    expect(stepNames(steps)).toEqual(['ecs-deploy', 'run-code', 'verify'])
    expect(header.getByRole('columnheader', { name: /^Step type/ })).toHaveAttribute('aria-sort', 'ascending')
    await user.click(header.getByRole('button', { name: /^Attempts/ }))
    expect(stepNames(steps)).toEqual(['verify', 'ecs-deploy', 'run-code'])
    await user.click(header.getByRole('button', { name: /^Time lost/ }))
    expect(stepNames(steps)).toEqual(['verify', 'ecs-deploy', 'run-code'])
  })

  it('filters the step types from the bar and sorts them from its menu', async () => {
    const user = userEvent.setup()
    const { location } = renderPage()
    const steps = await table()
    const bar = within(screen.getByRole('group', { name: 'Filter and sort' }))
    await user.click(bar.getByRole('button', { name: 'Flaky' }))
    await user.click(within(screen.getByRole('dialog', { name: 'Flaky' })).getByRole('checkbox', { name: /^Flaky 1/ }))
    expect(stepNames(steps)).toEqual(['verify'])
    expect(screen.getByRole('status')).toHaveTextContent('1 of 3 step types')
    expect(location().search).toContain('types-flaky=flaky')
    await user.click(screen.getByRole('button', { name: 'Reset' }))
    await user.click(screen.getByRole('button', { name: /^Sort:/ }))
    await user.click(screen.getByRole('radio', { name: 'Step type' }))
    expect(stepNames(await table())).toEqual(['ecs-deploy', 'run-code', 'verify'])
  })

  it('opens a step type per service, or per job when it is not run per service', async () => {
    const user = userEvent.setup()
    const { location } = renderPage('/step-health?label=prod&days=7')
    const steps = await table()
    const [verify, , runCode] = dataRows(steps)
    expect(within(runCode!).getByRole('link', { name: 'run-code' })).toHaveAttribute('href', expect.stringContaining('by=job'))
    await user.click(within(verify!).getByRole('link', { name: 'verify' }))
    const search = new URLSearchParams(location().search)
    expect(search.get('use')).toBe('verify')
    expect(search.has('by')).toBe(false)
    expect(search.get('label')).toBe('prod')
    expect(search.get('days')).toBe('7')
    expect(await screen.findByRole('heading', { level: 1, name: /verify/ })).toBeInTheDocument()
  })

  it('shows an empty state with no step types', async () => {
    server.use(http.get(path, () => HttpResponse.json({ ...stepTypesFixture(), types: [] })))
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
    const { location } = renderPage('/step-health?label=prod&environment=prod-01')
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
    renderPage('/step-health?label=prod')
    const group = await screen.findByRole('group', { name: 'Environment label' })
    await waitFor(() => expect(within(group).getAllByRole('button')).toHaveLength(4))
    expect(await optionLabels(user, await screen.findByLabelText('Environment'))).toEqual(['All environments', 'prod-01'])
  })

  it('keeps the open step type when a filter changes', async () => {
    const user = userEvent.setup()
    const { location } = renderPage('/step-health?use=verify&by=job')
    await chooseOption(user, await screen.findByLabelText('Period'), '7')
    await waitFor(() => expect(location().search).toContain('days=7'))
    expect(location().search).toContain('use=verify')
    expect(location().search).toContain('by=job')
  })
})
