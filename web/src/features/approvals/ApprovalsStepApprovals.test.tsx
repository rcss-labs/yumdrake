import { screen, within } from '@testing-library/react'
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
})
