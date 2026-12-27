import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'
import type { StepApproval } from '../../api/types'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { adminMe, mockState, server } from '../../test/server'

const route = '/approvals'

function waitingStepApproval(overrides: Partial<StepApproval> = {}): StepApproval {
  return {
    id: 7,
    run_id: 103,
    job: 'deploy-backends',
    environment: 'prod-01',
    step: 'approve-schema',
    key: 'schema',
    title: 'Confirm the schema migration',
    summary: '',
    link: '',
    groups: ['ops'],
    users: [],
    required: 2,
    requested_by: 'Yael Barak',
    requested_at: '2026-11-27T11:00:00Z',
    expires_at: '2026-11-27T15:00:00Z',
    state: 'open',
    decided_at: null,
    decided_by: [],
    comment: '',
    votes: [],
    may_decide: true,
    reason: '',
    ...overrides,
  }
}

function serveOpenStepApprovals(list: StepApproval[]) {
  server.use(http.get('/api/v1/step-approvals', () => HttpResponse.json({ step_approvals: list })))
}

describe('the approvals page: waiting in a run', () => {
  it('lists each open step approval with a link to its run', async () => {
    serveOpenStepApprovals([waitingStepApproval()])
    renderApp(<App />, { route, me: adminMe })
    const section = await screen.findByRole('region', { name: 'Waiting in a run' })
    expect(within(section).getByText('Confirm the schema migration')).toBeInTheDocument()
    expect(within(section).getByText('approve-schema')).toBeInTheDocument()
    expect(within(section).getByText('deploy-backends')).toBeInTheDocument()
    expect(within(section).getByText('prod-01')).toBeInTheDocument()
    expect(within(section).getByText('Needs 2 approvals')).toBeInTheDocument()
    expect(within(section).getByRole('link', { name: 'Run #103' })).toHaveAttribute('href', '/runs/103')
  })

  it('shows the summary and a safe details link on each row', async () => {
    serveOpenStepApprovals([waitingStepApproval({ summary: 'Drops the old index', link: 'https://example.test/change/9' })])
    renderApp(<App />, { route, me: adminMe })
    const section = await screen.findByRole('region', { name: 'Waiting in a run' })
    expect(within(section).getByText('Drops the old index')).toBeInTheDocument()
    expect(within(section).getByRole('link', { name: 'Details' })).toHaveAttribute('href', 'https://example.test/change/9')
  })

  it('shows no details link for an unsafe link', async () => {
    serveOpenStepApprovals([waitingStepApproval({ link: 'javascript:alert(1)' })])
    renderApp(<App />, { route, me: adminMe })
    const section = await screen.findByRole('region', { name: 'Waiting in a run' })
    expect(within(section).queryByRole('link', { name: 'Details' })).not.toBeInTheDocument()
  })

  it('hides the section when no step approval is open', async () => {
    const run = mockState().runs.find((candidate) => candidate.id === 103)
    if (run) run.state = 'queued'
    renderApp(<App />, { route, me: adminMe })
    expect(await screen.findByText('Nothing is waiting for approval')).toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'Waiting in a run' })).not.toBeInTheDocument()
  })

  it('shows the empty state only when neither list has anything', async () => {
    const run = mockState().runs.find((candidate) => candidate.id === 103)
    if (run) run.state = 'queued'
    serveOpenStepApprovals([waitingStepApproval()])
    renderApp(<App />, { route, me: adminMe })
    await screen.findByRole('region', { name: 'Waiting in a run' })
    expect(screen.queryByText('Nothing is waiting for approval')).not.toBeInTheDocument()
  })

  it('filters both groups with one bar, sorts inside each group, and hides a group nothing matches', async () => {
    serveOpenStepApprovals([
      waitingStepApproval({ id: 7, title: 'Confirm the schema migration', environment: 'prod-01', requested_by: 'Yael Barak' }),
      waitingStepApproval({ id: 8, title: 'Confirm the cache flush', environment: 'preprod-01', requested_by: 'Ron Shapira' }),
    ])
    renderApp(<App />, { route, me: adminMe })
    await screen.findByRole('region', { name: 'Waiting in a run' })
    const bar = within(screen.getByRole('group', { name: 'Filter and sort' }))
    expect(screen.getByRole('status')).toHaveTextContent('3 approvals')
    await userEvent.click(bar.getByRole('button', { name: 'Environment' }))
    await userEvent.click(within(screen.getByRole('dialog', { name: 'Environment' })).getByRole('checkbox', { name: /preprod-01/ }))
    await userEvent.keyboard('{Escape}')
    expect(screen.getByRole('status')).toHaveTextContent('1 of 3 approvals')
    expect(screen.queryByText('Confirm the schema migration')).not.toBeInTheDocument()
    expect(screen.getByText('Confirm the cache flush')).toBeInTheDocument()
    expect(screen.queryByRole('article', { name: /Yael Barak wants to run/ })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Reset' }))
    await userEvent.click(bar.getByRole('button', { name: /^Sort:/ }))
    await userEvent.click(screen.getByRole('radio', { name: 'Environment' }))
    await userEvent.keyboard('{Escape}')
    const titles = screen.getAllByText(/^Confirm the/).map((node) => node.textContent)
    expect(titles).toEqual(['Confirm the cache flush', 'Confirm the schema migration'])
  })

  it('lists the steps as the server sends them, the first to expire on top', async () => {
    serveOpenStepApprovals([
      waitingStepApproval({ id: 7, title: 'Confirm first', requested_at: '2026-11-01T08:00:00Z' }),
      waitingStepApproval({ id: 8, title: 'Confirm second', requested_at: '2026-11-01T09:00:00Z' }),
    ])
    renderApp(<App />, { route, me: adminMe })
    await screen.findByRole('region', { name: 'Waiting in a run' })
    expect(screen.getAllByText(/^Confirm (first|second)$/).map((node) => node.textContent)).toEqual(['Confirm first', 'Confirm second'])
  })

  it('says nothing matches, and keeps the bar, when the filters leave no approval', async () => {
    serveOpenStepApprovals([waitingStepApproval()])
    renderApp(<App />, { route, me: adminMe })
    await screen.findByRole('region', { name: 'Waiting in a run' })
    await userEvent.type(screen.getByRole('searchbox', { name: 'Search approvals' }), 'zzzz')
    expect(screen.getByText('No approval matches the filters')).toBeInTheDocument()
    expect(screen.getByRole('group', { name: 'Filter and sort' })).toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'Waiting in a run' })).not.toBeInTheDocument()
  })
})
