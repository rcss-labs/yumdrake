import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'
import type { AssistantCard } from '../../api/types'
import { adminMe, mockState, requests, runIds, server, viewerMe } from '../../test/server'
import { renderApp } from '../../test/render'
import { moveStoredRun, storedRun } from '../runs/runTestUtils'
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
    expect(await screen.findByRole('link', { name: /run #900/i })).toHaveAttribute('href', '/runs/900')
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
})
