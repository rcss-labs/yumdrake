import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { StepApproval } from '../../api/types'
import { renderApp } from '../../test/render'
import { adminMe, failNext, requests, server } from '../../test/server'
import { StepApprovalsPanel } from './StepApprovalsPanel'

const runId = 103

function approval(overrides: Partial<StepApproval> = {}): StepApproval {
  return {
    id: 7,
    run_id: runId,
    job: 'deploy-backends',
    environment: 'prod-01',
    step: 'approve-schema',
    key: 'schema',
    title: 'Confirm the schema migration',
    summary: 'Drops the old index\nbefore the new one is built',
    link: 'https://example.test/change/9',
    groups: ['ops', 'sec'],
    users: ['x@y.test'],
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

// How many times the run's approvals were read since the last serveApprovals call.
let listReads = 0

function serveApprovals(list: StepApproval[]) {
  listReads = 0
  server.use(
    http.get(`/api/v1/runs/${runId}/step-approvals`, () => {
      listReads += 1
      return HttpResponse.json({ step_approvals: list })
    }),
  )
}

describe('StepApprovalsPanel', () => {
  it('renders nothing when the run has no step approvals', async () => {
    renderApp(<StepApprovalsPanel runId={runId} />, { me: adminMe })
    await waitFor(() => expect(requests.some((request) => request.path === `/api/v1/runs/${runId}/step-approvals`)).toBe(true))
    expect(screen.queryByRole('heading', { name: 'Step approvals' })).not.toBeInTheDocument()
    expect(screen.queryByRole('article')).not.toBeInTheDocument()
  })

  it('says who may approve, how many approvals are needed and how many are in so far', async () => {
    serveApprovals([
      approval({
        votes: [{ person: { user_id: 2, email: 'ada@example.test', name: 'Ada' }, decision: 'approved', comment: '', at: '2026-11-27T11:05:00Z' }],
      }),
    ])
    renderApp(<StepApprovalsPanel runId={runId} />, { me: adminMe })
    const card = await screen.findByRole('article', { name: 'Confirm the schema migration' })
    expect(within(card).getByText('Groups: ops, sec · People: x@y.test')).toBeInTheDocument()
    expect(within(card).getByText('Needs 2 approvals')).toBeInTheDocument()
    expect(within(card).getByText('1 of 2 so far')).toBeInTheDocument()
  })

  it('posts the approval with the typed comment to the approve route', async () => {
    serveApprovals([approval()])
    renderApp(<StepApprovalsPanel runId={runId} />, { me: adminMe })
    const card = await screen.findByRole('article', { name: 'Confirm the schema migration' })
    await userEvent.type(within(card).getByRole('textbox', { name: 'Comment (optional)' }), 'Checked the index')
    await userEvent.click(within(card).getByRole('button', { name: 'Approve' }))
    await waitFor(() =>
      expect(requests.find((request) => request.method === 'POST')).toMatchObject({
        path: '/api/v1/step-approvals/7/approve',
        body: { comment: 'Checked the index' },
      }),
    )
  })

  it('asks before rejecting and posts the rejection once confirmed', async () => {
    serveApprovals([approval()])
    renderApp(<StepApprovalsPanel runId={runId} />, { me: adminMe })
    const card = await screen.findByRole('article', { name: 'Confirm the schema migration' })
    await userEvent.click(within(card).getByRole('button', { name: 'Reject' }))
    const dialog = await screen.findByRole('dialog')
    expect(requests.some((request) => request.method === 'POST')).toBe(false)
    await userEvent.click(within(dialog).getByRole('button', { name: 'Reject step' }))
    await waitFor(() =>
      expect(requests.find((request) => request.method === 'POST')).toMatchObject({ path: '/api/v1/step-approvals/7/reject' }),
    )
  })

  it('shows the server message inline when the decision fails', async () => {
    failNext('POST', '/api/v1/step-approvals/7/approve', 409, 'conflict', 'This approval was already decided.')
    serveApprovals([approval()])
    renderApp(<StepApprovalsPanel runId={runId} />, { me: adminMe })
    const card = await screen.findByRole('article', { name: 'Confirm the schema migration' })
    await userEvent.click(within(card).getByRole('button', { name: 'Approve' }))
    expect(await within(card).findByText('This approval was already decided.')).toBeInTheDocument()
  })

  it('hides the buttons and shows the reason when this person may not decide', async () => {
    serveApprovals([approval({ may_decide: false, reason: 'You are not in the approvers for this step.' })])
    renderApp(<StepApprovalsPanel runId={runId} />, { me: adminMe })
    const card = await screen.findByRole('article', { name: 'Confirm the schema migration' })
    expect(within(card).getByText('You are not in the approvers for this step.')).toBeInTheDocument()
    expect(within(card).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument()
    expect(within(card).queryByRole('button', { name: 'Reject' })).not.toBeInTheDocument()
    expect(within(card).queryByRole('textbox')).not.toBeInTheDocument()
  })

  it('shows who decided and when, and no buttons, once the request is approved', async () => {
    serveApprovals([
      approval({
        state: 'approved',
        decided_at: '2026-11-27T12:00:00Z',
        decided_by: [{ user_id: 2, email: 'ada@example.test', name: 'Ada' }],
      }),
    ])
    renderApp(<StepApprovalsPanel runId={runId} />, { me: adminMe })
    const card = await screen.findByRole('article', { name: 'Confirm the schema migration' })
    expect(within(card).getByText(/Approved by Ada/)).toBeInTheDocument()
    expect(within(card).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument()
    expect(within(card).queryByRole('button', { name: 'Reject' })).not.toBeInTheDocument()
  })

  it('opens the link in a new tab without giving the page back to it', async () => {
    serveApprovals([approval()])
    renderApp(<StepApprovalsPanel runId={runId} />, { me: adminMe })
    const card = await screen.findByRole('article', { name: 'Confirm the schema migration' })
    const details = within(card).getByRole('link', { name: 'Details' })
    expect(details).toHaveAttribute('href', 'https://example.test/change/9')
    expect(details).toHaveAttribute('target', '_blank')
    expect(details).toHaveAttribute('rel', 'noopener noreferrer')
  })

  it.each(['javascript:alert(1)', '/\\evil.example', '//evil.example'])('shows no Details link for the unsafe link %s', async (link) => {
    serveApprovals([approval({ link })])
    renderApp(<StepApprovalsPanel runId={runId} />, { me: adminMe })
    const card = await screen.findByRole('article', { name: 'Confirm the schema migration' })
    expect(within(card).queryByRole('link', { name: 'Details' })).not.toBeInTheDocument()
  })

  it('lists an open request before a closed one, even when the closed one was requested earlier', async () => {
    serveApprovals([
      approval({ id: 1, title: 'Closed first', state: 'approved', requested_at: '2026-11-27T09:00:00Z', decided_at: '2026-11-27T09:30:00Z' }),
      approval({ id: 2, title: 'Open later', requested_at: '2026-11-27T10:00:00Z' }),
    ])
    renderApp(<StepApprovalsPanel runId={runId} />, { me: adminMe })
    await screen.findByRole('article', { name: 'Open later' })
    const titles = screen.getAllByRole('article').map((article) => article.querySelector('h3')?.textContent)
    expect(titles).toEqual(['Open later', 'Closed first'])
  })

  it('counts only the approvals in "so far", not the rejections', async () => {
    serveApprovals([
      approval({
        required: 3,
        votes: [
          { person: { user_id: 2, email: 'ada@example.test', name: 'Ada' }, decision: 'approved', comment: '', at: '2026-11-27T11:05:00Z' },
          { person: { user_id: 3, email: 'bo@example.test', name: 'Bo' }, decision: 'rejected', comment: 'Not yet', at: '2026-11-27T11:06:00Z' },
        ],
      }),
    ])
    renderApp(<StepApprovalsPanel runId={runId} />, { me: adminMe })
    const card = await screen.findByRole('article', { name: 'Confirm the schema migration' })
    expect(within(card).getByText('1 of 3 so far')).toBeInTheDocument()
    expect(within(card).getByText('Not yet', { exact: false })).toBeInTheDocument()
  })

  it('shows an error note when the approvals cannot be loaded', async () => {
    failNext('GET', `/api/v1/runs/${runId}/step-approvals`, 500, 'internal', 'Could not load the step approvals.')
    renderApp(<StepApprovalsPanel runId={runId} />, { me: adminMe })
    expect(await screen.findByRole('alert')).toHaveTextContent('Could not load the step approvals.')
  })

  it('shows the comment of a closed request under its state', async () => {
    serveApprovals([
      approval({
        state: 'cancelled',
        comment: 'Superseded by the next release.',
        decided_at: '2026-11-27T12:00:00Z',
      }),
    ])
    renderApp(<StepApprovalsPanel runId={runId} />, { me: adminMe })
    const card = await screen.findByRole('article', { name: 'Confirm the schema migration' })
    expect(within(card).getByText('Superseded by the next release.')).toBeInTheDocument()
  })

  it('reloads the approvals after a refused decision, so a stale card is corrected', async () => {
    failNext('POST', '/api/v1/step-approvals/7/approve', 409, 'conflict', 'This approval was already decided.')
    serveApprovals([approval()])
    renderApp(<StepApprovalsPanel runId={runId} />, { me: adminMe })
    const card = await screen.findByRole('article', { name: 'Confirm the schema migration' })
    const readsBefore = listReads
    await userEvent.click(within(card).getByRole('button', { name: 'Approve' }))
    await within(card).findByText('This approval was already decided.')
    await waitFor(() => expect(listReads).toBeGreaterThan(readsBefore))
  })

  describe('while the run is not final', () => {
    beforeEach(() => {
      vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'setTimeout', 'clearTimeout', 'Date'], shouldAdvanceTime: true })
    })
    afterEach(() => {
      vi.useRealTimers()
    })

    it('refreshes the approvals every 15 seconds', async () => {
      serveApprovals([approval()])
      renderApp(<StepApprovalsPanel runId={runId} runFinal={false} />, { me: adminMe })
      await screen.findByRole('article', { name: 'Confirm the schema migration' })
      const before = listReads
      await act(async () => {
        await vi.advanceTimersByTimeAsync(15_000)
      })
      await waitFor(() => expect(listReads).toBeGreaterThan(before))
    })

    it('stops refreshing once the run is final', async () => {
      serveApprovals([approval()])
      renderApp(<StepApprovalsPanel runId={runId} runFinal />, { me: adminMe })
      await screen.findByRole('article', { name: 'Confirm the schema migration' })
      const before = listReads
      await act(async () => {
        await vi.advanceTimersByTimeAsync(45_000)
      })
      expect(listReads).toBe(before)
    })
  })
})
