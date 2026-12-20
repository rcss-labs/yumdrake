import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'
import type { AssistantCard } from '../../api/types'
import { adminMe, mockState, requests, runIds, server, viewerMe } from '../../test/server'
import { renderApp } from '../../test/render'
import { moveStoredRun, storedRun } from '../runs/runTestUtils'
import { serviceProgress } from '../runs/runModel'
import { ActionCard } from './ActionCard'
import { CARD_HEADER } from './cardModel'
import { S } from './strings'

const rerunCard: AssistantCard = { id: 'card-rerun', kind: 'rerun_failed', run_id: runIds.partiallySucceeded, params: {}, reason: 'Two services failed.' }
const cancelCard: AssistantCard = { id: 'card-cancel', kind: 'cancel', run_id: runIds.running, params: {}, reason: 'It is stuck.' }

const runReads = (id: number) => requests.filter((request) => request.method === 'GET' && request.path === `/api/v1/runs/${id}`).length

describe('ActionCard', () => {
  it('the button is disabled without the grant and names it', async () => {
    renderApp(<ActionCard card={cancelCard} />, { me: viewerMe })
    expect(await screen.findByText(S.missingGrant('Cancel runs'))).toBeInTheDocument()
    expect(screen.getByRole('button', { name: S.reviewAndConfirm })).toBeDisabled()
    expect(screen.getByText('Cancel run #104')).toBeInTheDocument()
    expect(screen.getByText('It is stuck.')).toBeInTheDocument()
  })

  it('the dialog reads the run again', async () => {
    renderApp(<ActionCard card={cancelCard} />, { me: adminMe })
    const button = await screen.findByRole('button', { name: S.reviewAndConfirm })
    await waitFor(() => expect(button).toBeEnabled())
    const before = runReads(runIds.running)
    moveStoredRun(runIds.running, 'queued')
    await userEvent.click(button)
    const dialog = await screen.findByRole('dialog')
    await waitFor(() => expect(runReads(runIds.running)).toBeGreaterThan(before))
    expect(await within(dialog).findByText(/queued/)).toBeInTheDocument()
    expect(within(dialog).getByText(new RegExp(S.runsAsYou))).toBeInTheDocument()
  })

  it('confirm sends the card header', async () => {
    const seen: (string | null)[] = []
    server.use(
      http.post('/api/v1/runs/:id/rerun-failed', ({ request }) => {
        seen.push(request.headers.get(CARD_HEADER))
        return HttpResponse.json({ ...storedRun(runIds.partiallySucceeded), id: 900 }, { status: 201 })
      }),
    )
    renderApp(<ActionCard card={rerunCard} />, { me: adminMe })
    const button = await screen.findByRole('button', { name: S.reviewAndConfirm })
    await waitFor(() => expect(button).toBeEnabled())
    await userEvent.click(button)
    const dialog = await screen.findByRole('dialog')
    const confirm = within(dialog).getByRole('button', { name: 'Re-run failed' })
    await waitFor(() => expect(confirm).toBeEnabled())
    await userEvent.click(confirm)
    await waitFor(() => expect(seen).toEqual(['card-rerun']))
    expect(await screen.findByText('Run #900 started')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: S.viewRun })).toHaveAttribute('href', '/runs/900')
    expect(screen.queryByRole('button', { name: S.reviewAndConfirm })).not.toBeInTheDocument()
  })

  it('cancel sends the card header', async () => {
    const seen: (string | null)[] = []
    server.use(
      http.post('/api/v1/runs/:id/cancel', ({ request }) => {
        seen.push(request.headers.get(CARD_HEADER))
        return HttpResponse.json(storedRun(runIds.running))
      }),
    )
    renderApp(<ActionCard card={cancelCard} />, { me: adminMe })
    const button = await screen.findByRole('button', { name: S.reviewAndConfirm })
    await waitFor(() => expect(button).toBeEnabled())
    await userEvent.click(button)
    const dialog = await screen.findByRole('dialog')
    const confirm = within(dialog).getByRole('button', { name: 'Cancel run' })
    await waitFor(() => expect(confirm).toBeEnabled())
    await userEvent.click(confirm)
    await waitFor(() => expect(seen).toEqual(['card-cancel']))
  })

  it('a run that can no longer be re-run disables confirm', async () => {
    renderApp(<ActionCard card={rerunCard} />, { me: adminMe })
    const button = await screen.findByRole('button', { name: S.reviewAndConfirm })
    await waitFor(() => expect(button).toBeEnabled())
    moveStoredRun(runIds.partiallySucceeded, 'running')
    await userEvent.click(button)
    const dialog = await screen.findByRole('dialog')
    expect(await within(dialog).findByText(S.cannotRerun)).toBeInTheDocument()
    expect(within(dialog).getByRole('button', { name: 'Re-run failed' })).toBeDisabled()
  })

  it('a run card links to the job run form', async () => {
    const job = mockState().jobs[0]!
    const card: AssistantCard = { id: 'card-run', kind: 'run', job_id: job.id, params: { environment: 'hetzner-01' }, reason: 'Ship it.' }
    renderApp(<ActionCard card={card} />, { me: adminMe })
    const link = await screen.findByRole('link', { name: S.reviewAndConfirm })
    expect(link).toHaveAttribute('href', `/jobs/${job.id}?tab=run&env=hetzner-01&assistant_card=card-run`)
    expect(screen.getByText(`Run ${job.title} in hetzner-01`)).toBeInTheDocument()
  })

  it('shows what it would do: the run, the services still to update and the version', async () => {
    renderApp(<ActionCard card={rerunCard} />, { me: adminMe })
    const details = await screen.findByRole('group', { name: S.cardDetails })
    const run = storedRun(runIds.partiallySucceeded)
    const todo = serviceProgress(run).filter((service) => !service.updated)
    expect(within(details).getByText(S.detailRun).nextElementSibling).toHaveTextContent(`#${runIds.partiallySucceeded}`)
    expect(within(details).getByText(S.detailServices).nextElementSibling).toHaveTextContent(todo.map((service) => service.service).join(', '))
    expect(within(details).getByText(S.detailVersion).nextElementSibling).toHaveTextContent(todo[0]?.version ?? '')
    expect(screen.getByText(S.runsAsYou)).toBeInTheDocument()
  })

  it('a cancel card says the cancellation was requested, not that a run started', async () => {
    server.use(http.post('/api/v1/runs/:id/cancel', () => HttpResponse.json(storedRun(runIds.running))))
    renderApp(<ActionCard card={cancelCard} />, { me: adminMe })
    const button = await screen.findByRole('button', { name: S.reviewAndConfirm })
    await waitFor(() => expect(button).toBeEnabled())
    await userEvent.click(button)
    const dialog = await screen.findByRole('dialog')
    const confirm = within(dialog).getByRole('button', { name: 'Cancel run' })
    await waitFor(() => expect(confirm).toBeEnabled())
    await userEvent.click(confirm)
    expect(await screen.findByText(S.cancelRequested(runIds.running))).toBeInTheDocument()
  })

  it('shows the risk pill only when the turn had a risk', async () => {
    const { rerender } = renderApp(<ActionCard card={rerunCard} risk="medium" />, { me: adminMe })
    expect(await screen.findByText(S.riskLevel.medium)).toBeInTheDocument()
    rerender(<ActionCard card={rerunCard} />)
    expect(screen.queryByText(S.riskLevel.medium)).not.toBeInTheDocument()
  })

  it('marks the card opened once, when the person opens the review', async () => {
    const opened = () => requests.filter((request) => request.method === 'POST' && request.path === '/api/v1/assistant/cards/card-rerun/opened')
    renderApp(<ActionCard card={rerunCard} />, { me: adminMe })
    const button = await screen.findByRole('button', { name: S.reviewAndConfirm })
    await waitFor(() => expect(button).toBeEnabled())
    expect(opened()).toHaveLength(0)
    await userEvent.click(button)
    const dialog = await screen.findByRole('dialog')
    await waitFor(() => expect(opened()).toHaveLength(1))
    await userEvent.click(within(dialog).getByRole('button', { name: 'Go back' }))
    await userEvent.click(button)
    await screen.findByRole('dialog')
    expect(opened()).toHaveLength(1)
  })

  it('marks a run card opened when its review link is followed', async () => {
    const job = mockState().jobs[0]!
    const card: AssistantCard = { id: 'card-run', kind: 'run', job_id: job.id, params: { environment: 'hetzner-01' }, reason: 'Ship it.' }
    renderApp(<ActionCard card={card} />, { me: adminMe })
    await userEvent.click(await screen.findByRole('link', { name: S.reviewAndConfirm }))
    await waitFor(() =>
      expect(requests.some((request) => request.method === 'POST' && request.path === '/api/v1/assistant/cards/card-run/opened')).toBe(true),
    )
  })
})
