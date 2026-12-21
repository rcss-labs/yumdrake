import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it, vi } from 'vitest'
import { adminMe, delayNext, eventSources, failNext, jobManagerMe, mockState, qaMe, requests, runIds, server, viewerMe } from '../../test/server'
import type { ApprovalItem, Me } from '../../api/types'
import { AssistantContext, type AssistantApi } from '../assistant/context'
import { S } from '../assistant/strings'
import { assistantStatusFixture } from '../../test/fixtures'
import { renderApp } from '../../test/render'
import { RunActions } from './RunActions'
import { selectionToRepeat } from './runModel'
import { actionNames, moveStoredRun, renderRun, storedRun } from './runTestUtils'

const grantee = (id: number, ...actions: Me['grants'][number]['action'][]): Me => ({
  ...viewerMe,
  id,
  name: `Grantee ${id}`,
  grants: actions.map((action) => ({ action, label: '', environment: '', folder_id: 0 })),
})

const posts = (suffix: string) => requests.filter((request) => request.method === 'POST' && request.path.endsWith(suffix))

describe('which buttons each state shows an admin', () => {
  const cases: { name: string; id: number; prepare?: () => void; buttons: string[] }[] = [
    { name: 'resolving', id: runIds.planned, prepare: () => moveStoredRun(runIds.planned, 'resolving'), buttons: [] },
    { name: 'planned', id: runIds.planned, buttons: ['Start', 'Discard'] },
    { name: 'waiting_approval', id: runIds.waitingApproval, buttons: ['Approve', 'Reject', 'Cancel'] },
    { name: 'queued', id: runIds.running, prepare: () => moveStoredRun(runIds.running, 'queued'), buttons: ['Cancel'] },
    { name: 'running', id: runIds.running, buttons: ['Cancel'] },
    { name: 'cancelling', id: runIds.running, prepare: () => moveStoredRun(runIds.running, 'cancelling'), buttons: [] },
    { name: 'needs_reconciliation', id: runIds.needsReconciliation, buttons: [] },
    { name: 'succeeded', id: runIds.succeeded, buttons: ['Restore'] },
    { name: 'partially_succeeded', id: runIds.partiallySucceeded, buttons: ['Re-run failed', 'Restore'] },
    { name: 'failed', id: runIds.partiallySucceeded, prepare: () => moveStoredRun(runIds.partiallySucceeded, 'failed'), buttons: ['Re-run failed', 'Restore'] },
    { name: 'cancelled', id: runIds.partiallySucceeded, prepare: () => moveStoredRun(runIds.partiallySucceeded, 'cancelled'), buttons: ['Re-run failed', 'Restore'] },
    { name: 'invalidated', id: runIds.invalidated, buttons: ['Run again'] },
    { name: 'rejected', id: runIds.waitingApproval, prepare: () => moveStoredRun(runIds.waitingApproval, 'rejected'), buttons: ['Run again'] },
    { name: 'expired', id: runIds.waitingApproval, prepare: () => moveStoredRun(runIds.waitingApproval, 'expired'), buttons: ['Run again'] },
  ]

  it.each(cases)('$name', async ({ id, prepare, buttons }) => {
    prepare?.()
    renderRun(id, adminMe)
    await screen.findByTestId('run-lead')
    if (buttons.length === 0) {
      await waitFor(() => expect(screen.queryByRole('group', { name: 'Run actions' })).not.toBeInTheDocument())
    } else {
      // Approve and Reject wait for the approvals list, so the bar may fill in after it first shows.
      await waitFor(async () => expect(await actionNames()).toEqual(buttons))
    }
  })

  it('offers no Re-run failed on a failed restore run, which the server always refuses', async () => {
    moveStoredRun(runIds.partiallySucceeded, 'failed', { kind: 'restore' })
    renderRun(runIds.partiallySucceeded, adminMe)
    await screen.findByTestId('run-lead')
    await waitFor(() => expect(requests.some((request) => request.path.endsWith('/plan'))).toBe(true))
    expect(screen.queryByRole('button', { name: 'Re-run failed' })).not.toBeInTheDocument()
  })

  it('offers no Run again on an invalidated restore run, which the server always refuses', async () => {
    moveStoredRun(runIds.invalidated, 'invalidated', { kind: 'restore' })
    renderRun(runIds.invalidated, adminMe)
    await screen.findByTestId('run-lead')
    await waitFor(() => expect(requests.some((request) => request.path.endsWith('/plan'))).toBe(true))
    expect(screen.queryByRole('button', { name: 'Run again' })).not.toBeInTheDocument()
  })

  it('hides Restore when nothing was updated', async () => {
    const run = moveStoredRun(runIds.partiallySucceeded, 'failed')
    for (const leg of run.legs) if (leg.kind === 'step') leg.state = leg.state === 'succeeded' ? 'failed' : leg.state
    renderRun(runIds.partiallySucceeded, adminMe)
    expect(await actionNames()).toEqual(['Re-run failed'])
  })
})

describe('Restore after the actions that deploy no version', () => {
  it.each([
    ['is hidden when every step of the run only restarts, checks, shuts down or resumes', ['ecs-restart', 'verify', 'ecs-shutdown', 'ecs-resume']],
    ['is hidden when the run only copied S3 objects, ran code or invalidated a cache', ['s3-action', 'run-code', 'cf-invalidation']],
  ])('%s', async (_name, uses) => {
    const run = moveStoredRun(runIds.succeeded, 'succeeded')
    run.steps.forEach((step, index) => {
      step.use = uses[index % uses.length]!
    })
    renderRun(runIds.succeeded, adminMe)
    await screen.findByTestId('run-lead')
    await waitFor(() => expect(requests.some((request) => request.path.endsWith('/plan'))).toBe(true))
    expect(screen.queryByRole('button', { name: 'Restore' })).not.toBeInTheDocument()
  })

  it('is offered for a run whose only changing step is a publish, and says the site is put back file by file', async () => {
    const run = moveStoredRun(runIds.succeeded, 'succeeded')
    run.steps.forEach((step) => {
      step.use = 's3-publish'
    })
    renderRun(runIds.succeeded, adminMe)
    await userEvent.click(await screen.findByRole('button', { name: 'Restore' }))
    expect(await screen.findByRole('dialog')).toHaveTextContent('A published site is put back file by file; a file that changed since the run is left alone.')
  })

  it.each(['route53-record', 'cf-origin', 'lambda-deploy'])('is offered for a run whose only changing step is a %s step, which the server restores', async (use) => {
    const run = moveStoredRun(runIds.succeeded, 'succeeded')
    run.steps.forEach((step) => {
      step.use = use
    })
    renderRun(runIds.succeeded, adminMe)
    expect(await screen.findByRole('button', { name: 'Restore' })).toBeInTheDocument()
  })

  it('is offered on a restore run that put a site back, so the restore can be restored', async () => {
    const run = moveStoredRun(runIds.succeeded, 'succeeded', { kind: 'restore' })
    run.steps.forEach((step) => {
      step.use = 'restore-publish'
    })
    renderRun(runIds.succeeded, adminMe)
    expect(await actionNames()).toEqual(['Restore'])
  })

  it('is still shown beside such a step when a deploy step succeeded', async () => {
    const run = moveStoredRun(runIds.succeeded, 'succeeded')
    run.steps.push({ ...run.steps[0]!, id: 9999, name: 'check', use: 'verify', position: 9 })
    renderRun(runIds.succeeded, adminMe)
    expect(await actionNames()).toEqual(['Restore'])
  })
})

describe('a person who may only view', () => {
  it.each([
    ['planned', runIds.planned],
    ['waiting approval', runIds.waitingApproval],
    ['running', runIds.running],
    ['partly succeeded', runIds.partiallySucceeded],
    ['succeeded', runIds.succeeded],
    ['invalidated', runIds.invalidated],
  ])('sees no buttons on a %s run', async (_name, id) => {
    renderRun(id, viewerMe)
    await screen.findByTestId('run-lead')
    expect(screen.queryByRole('group', { name: 'Run actions' })).not.toBeInTheDocument()
    expect(within(document.body).queryAllByRole('button', { name: /^(Start|Discard|Cancel|Approve|Reject|Restore|Re-run failed|Run again)$/ })).toEqual([])
  })

  it('does not ask for the approvals list, and shows no reason', async () => {
    renderRun(runIds.waitingApproval, viewerMe)
    await screen.findByTestId('run-lead')
    expect(requests.some((request) => request.path === '/api/v1/approvals')).toBe(false)
    expect(screen.queryByText(/You do not have permission to approve/)).not.toBeInTheDocument()
  })
})

describe('the approvals row decides Approve and Reject', () => {
  const row = (extra: Partial<ApprovalItem>): ApprovalItem => ({ run_id: runIds.waitingApproval, job_id: 'x', environment: 'prod-01', requested_by_name: 'Yael Barak', requested_at: '', expires_at: '', versions: [], can_approve: true, reason: '', ...extra })
  let answered = false
  const answerWith = (rows: ApprovalItem[]) => {
    answered = false
    server.use(
      http.get('/api/v1/approvals', () => {
        answered = true
        return HttpResponse.json({ approvals: rows })
      }),
    )
  }

  it('shows Approve and Reject when the row for this run says the viewer can approve', async () => {
    answerWith([row({ can_approve: true })])
    renderRun(runIds.waitingApproval, adminMe)
    await waitFor(async () => expect(await actionNames()).toEqual(['Approve', 'Reject', 'Cancel']))
  })

  it('shows the reason and no Approve or Reject when the row says the viewer cannot', async () => {
    answerWith([row({ can_approve: false, reason: 'You asked for this run.' })])
    renderRun(runIds.waitingApproval, adminMe)
    expect(await screen.findByText('You asked for this run.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Reject' })).not.toBeInTheDocument()
  })

  it('shows no Approve or Reject when no row is for this run', async () => {
    answerWith([row({ run_id: 999 })])
    renderRun(runIds.waitingApproval, adminMe)
    await waitFor(() => expect(answered).toBe(true))
    expect(await actionNames()).toEqual(['Cancel'])
    expect(screen.queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Reject' })).not.toBeInTheDocument()
  })
})

describe('permissions pick the buttons', () => {
  it('Discard needs cancel, not run', async () => {
    renderRun(runIds.planned, grantee(adminMe.id, 'run'))
    expect(await actionNames()).toEqual(['Start'])
  })

  it('Discard shows with cancel alone', async () => {
    renderRun(runIds.planned, grantee(22, 'cancel'))
    expect(await actionNames()).toEqual(['Discard'])
  })

  it('Restore needs restore', async () => {
    renderRun(runIds.succeeded, grantee(23, 'run'))
    await screen.findByTestId('run-lead')
    expect(screen.queryByRole('button', { name: 'Restore' })).not.toBeInTheDocument()
  })

  it('Start of a restore needs restore, not run', async () => {
    moveStoredRun(runIds.planned, 'planned', { kind: 'restore' })
    renderRun(runIds.planned, grantee(24, 'run'))
    await screen.findByTestId('run-lead')
    await waitFor(() => expect(requests.find((request) => request.path.endsWith('/plan'))?.status).toBe(200))
    expect(screen.queryByRole('button', { name: 'Start' })).not.toBeInTheDocument()
  })

  it('Start of a restore shows with restore alone', async () => {
    moveStoredRun(runIds.planned, 'planned', { kind: 'restore' })
    renderRun(runIds.planned, grantee(adminMe.id, 'restore'))
    expect(await actionNames()).toEqual(['Start'])
  })

  it('the requester sees the reason instead of Approve and Reject', async () => {
    renderRun(runIds.waitingApproval, { ...jobManagerMe, grants: [...jobManagerMe.grants, { action: 'approve', label: '', environment: '', folder_id: 0 }] })
    expect(await screen.findByText('You started this run, so someone else has to approve it.')).toBeInTheDocument()
    expect(screen.queryByRole('group', { name: 'Run actions' })).not.toBeInTheDocument()
  })
})

describe('Start', () => {
  it('starts a dev run at once with the manifest id', async () => {
    renderRun(runIds.planned, adminMe)
    await screen.findByRole('button', { name: 'Start' })
    await userEvent.click(screen.getByRole('button', { name: 'Start' }))
    await waitFor(() => expect(posts('/start')).toHaveLength(1))
    expect(posts('/start')[0]!.body).toEqual({ manifest_id: storedRun(runIds.planned).manifest_id })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('asks first in prod, then posts the manifest id', async () => {
    const run = moveStoredRun(runIds.waitingApproval, 'planned', { approval: null })
    run.label = 'prod'
    run.approval_required = true
    run.requested_by = adminMe.id
    renderRun(run.id, adminMe)
    await userEvent.click(await screen.findByRole('button', { name: 'Start' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByRole('heading', { name: 'Start in prod-01?' })).toBeInTheDocument()
    expect(posts('/start')).toHaveLength(0)
    await userEvent.click(within(dialog).getByRole('button', { name: 'Start in prod' }))
    await waitFor(() => expect(posts('/start')).toHaveLength(1))
    expect(posts('/start')[0]!.body).toEqual({ manifest_id: run.manifest_id })
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it.each([
    ['asks first when the job needs approval in the environment label, whatever the label is', 'staging-eu', true],
    ['starts at once in a label that needs no approval', 'staging-eu', false],
    ['starts at once in prod when the job has no approval rule for it', 'prod', false],
  ])('%s', async (_name, label, approvalRequired) => {
    const run = moveStoredRun(runIds.waitingApproval, 'planned', { approval: null })
    run.label = label
    run.approval_required = approvalRequired
    run.requested_by = adminMe.id
    renderRun(run.id, adminMe)
    await userEvent.click(await screen.findByRole('button', { name: 'Start' }))
    if (approvalRequired) {
      expect(await screen.findByRole('dialog')).toBeInTheDocument()
      expect(posts('/start')).toHaveLength(0)
    } else {
      await waitFor(() => expect(posts('/start')).toHaveLength(1))
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    }
  })

  it('is hidden from someone who did not plan the run, admins included, and says who can start it', async () => {
    const run = storedRun(runIds.planned)
    expect(run.requested_by).toBe(adminMe.id)
    for (const other of [grantee(31, 'run'), { ...adminMe, id: 99, name: 'Other Admin' }]) {
      const view = renderRun(runIds.planned, other)
      await screen.findByTestId('run-lead')
      await waitFor(() => expect(requests.find((request) => request.path.endsWith('/plan'))?.status).toBe(200))
      expect(screen.queryByRole('button', { name: 'Start' })).not.toBeInTheDocument()
      expect(screen.getByText(`Only ${run.requested_by_name} can start this run. Plan your own to start it yourself.`)).toBeInTheDocument()
      view.unmount()
    }
  })

  it('is hidden while the plan has a failed check', async () => {
    renderRun(runIds.plannedFailedCheck, adminMe)
    await screen.findByTestId('run-lead')
    await waitFor(() => expect(requests.some((request) => request.path === `/api/v1/runs/${runIds.plannedFailedCheck}/plan`)).toBe(true))
    await waitFor(() => expect(requests.find((request) => request.path.endsWith('/plan'))?.status).toBe(200))
    expect(screen.queryByRole('button', { name: 'Start' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Discard' })).toBeInTheDocument()
  })

  it('is hidden until the plan has loaded', async () => {
    const { delayNext } = await import('../../test/server')
    delayNext('GET', `/api/v1/runs/${runIds.planned}/plan`, 300)
    renderRun(runIds.planned, adminMe)
    await screen.findByTestId('run-lead')
    expect(screen.queryByRole('button', { name: 'Start' })).not.toBeInTheDocument()
    expect(await screen.findByRole('button', { name: 'Start' })).toBeInTheDocument()
  })

  it('a person with run in dev may start but not discard (Discard needs cancel)', async () => {
    for (const check of mockState().plans[runIds.plannedFailedCheck]!.checks) check.status = 'passed'
    renderRun(runIds.plannedFailedCheck, qaMe)
    expect(await actionNames()).toEqual(['Start'])
    expect(screen.queryByRole('button', { name: 'Discard' })).not.toBeInTheDocument()
  })

  it('says why Start is missing when the plan cannot be loaded, and Try again loads it', async () => {
    failNext('GET', `/api/v1/runs/${runIds.planned}/plan`, 500, 'internal', 'plan store down')
    renderRun(runIds.planned, adminMe)
    expect(await screen.findByText(/Start is hidden until the plan loads/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Start' })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }))
    expect(await screen.findByRole('button', { name: 'Start' })).toBeInTheDocument()
  })

  it('a restore-only person sees the plan-failed notice on a restore', async () => {
    moveStoredRun(runIds.planned, 'planned', { kind: 'restore' })
    failNext('GET', `/api/v1/runs/${runIds.planned}/plan`, 500, 'internal', 'plan store down')
    renderRun(runIds.planned, grantee(adminMe.id, 'restore'))
    expect(await screen.findByText(/Start is hidden until the plan loads/)).toBeInTheDocument()
  })
})

describe('Cancel and Discard', () => {
  it('Cancel explains what will and will not happen, then cancels', async () => {
    renderRun(runIds.running, adminMe)
    await userEvent.click(await screen.findByRole('button', { name: 'Cancel' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('Steps that have not started will not run. Services already rolling will finish. Nothing is rolled back.')).toBeInTheDocument()
    expect(posts('/cancel')).toHaveLength(0)
    await userEvent.click(within(dialog).getByRole('button', { name: 'Cancel run' }))
    await waitFor(() => expect(posts('/cancel')).toHaveLength(1))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(posts('/cancel')[0]!.path).toBe(`/api/v1/runs/${runIds.running}/cancel`)
  })

  it('Go back leaves the run alone', async () => {
    renderRun(runIds.running, adminMe)
    await userEvent.click(await screen.findByRole('button', { name: 'Cancel' }))
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Go back' }))
    expect(posts('/cancel')).toHaveLength(0)
  })

  it('Discard asks, then posts to cancel', async () => {
    renderRun(runIds.planned, adminMe)
    await userEvent.click(await screen.findByRole('button', { name: 'Discard' }))
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Discard plan' }))
    await waitFor(() => expect(posts('/cancel')).toHaveLength(1))
    expect(posts('/cancel')[0]!.path).toBe(`/api/v1/runs/${runIds.planned}/cancel`)
  })
})

describe('Approve and Reject', () => {
  it('Approve posts the manifest id the page shows and the buttons go away', async () => {
    renderRun(runIds.waitingApproval, adminMe)
    await userEvent.click(await screen.findByRole('button', { name: 'Approve' }))
    await waitFor(() => expect(posts('/approve')).toHaveLength(1))
    expect(posts('/approve')[0]!.body).toEqual({ manifest_id: storedRun(runIds.waitingApproval).manifest_id })
    await waitFor(async () => expect(await actionNames()).toEqual(['Cancel']))
    expect(screen.getByTestId('run-lead')).toHaveTextContent('Waiting for its turn')
  })

  it('Approve and Reject stay disabled while the plan loads, and Approve sends the id of the plan shown', async () => {
    mockState().plans[runIds.waitingApproval]!.id = 'shown-plan-id'
    delayNext('GET', `/api/v1/runs/${runIds.waitingApproval}/plan`, 300)
    renderRun(runIds.waitingApproval, adminMe)
    const approve = await screen.findByRole('button', { name: 'Approve' })
    expect(approve).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Reject' })).toBeDisabled()
    await waitFor(() => expect(approve).toBeEnabled())
    await userEvent.click(approve)
    await waitFor(() => expect(posts('/approve')).toHaveLength(1))
    expect(posts('/approve')[0]!.body).toEqual({ manifest_id: 'shown-plan-id' })
  })

  it('Approve and Reject stay disabled when the plan could not be loaded, and say why', async () => {
    failNext('GET', `/api/v1/runs/${runIds.waitingApproval}/plan`, 500, 'internal', 'plan store down')
    failNext('GET', `/api/v1/runs/${runIds.waitingApproval}/plan`, 500, 'internal', 'plan store down')
    renderRun(runIds.waitingApproval, adminMe)
    const approve = await screen.findByRole('button', { name: 'Approve' })
    expect(await screen.findByText(/Approve and Reject wait for the plan/)).toBeInTheDocument()
    expect(approve).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Reject' })).toBeDisabled()
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Approve' })).toBeEnabled())
  })

  it('Reject asks first', async () => {
    renderRun(runIds.waitingApproval, adminMe)
    await userEvent.click(await screen.findByRole('button', { name: 'Reject' }))
    const dialog = await screen.findByRole('dialog')
    expect(posts('/reject')).toHaveLength(0)
    await userEvent.click(within(dialog).getByRole('button', { name: 'Reject run' }))
    await waitFor(() => expect(posts('/reject')).toHaveLength(1))
    await waitFor(async () => expect(await actionNames()).toEqual(['Run again']))
  })
})

describe('the message after a refused action', () => {
  it('goes away when a later state event changes the state again', async () => {
    renderRun(runIds.waitingApproval, adminMe)
    await screen.findByRole('button', { name: 'Approve' })
    moveStoredRun(runIds.waitingApproval, 'rejected', { end_reason: 'rejected by Yael Barak' })
    failNext('POST', `/api/v1/runs/${runIds.waitingApproval}/approve`, 409, 'conflict', 'This run was already decided.')
    await userEvent.click(screen.getByRole('button', { name: 'Approve' }))
    expect(await screen.findByText('This run was already decided.')).toBeInTheDocument()
    await waitFor(async () => expect(await actionNames()).toEqual(['Run again']))
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('Rejected')
    const run = storedRun(runIds.waitingApproval)
    await waitFor(() => expect(eventSources.all.length).toBeGreaterThan(0))
    act(() => {
      eventSources.last()?.open()
      eventSources.last()?.emit('state', {
        id: run.id,
        state: 'queued',
        wait_reason: 'Waiting for its turn',
        end_reason: '',
        state_changed_at: '2026-11-27T12:02:00Z',
        started_at: null,
        finished_at: null,
        cancel_requested: false,
        legs: run.legs,
        locks: [],
        summary: run.summary,
      })
    })
    await waitFor(() => expect(screen.queryByText('This run was already decided.')).not.toBeInTheDocument())
  })
})

describe('Re-run failed', () => {
  it('posts and goes to the new run', async () => {
    const view = renderRun(runIds.partiallySucceeded, adminMe)
    await userEvent.click(await screen.findByRole('button', { name: 'Re-run failed' }))
    await waitFor(() => expect(posts('/rerun-failed')).toHaveLength(1))
    expect(posts('/rerun-failed')[0]!.body).toEqual({ start: true })
    await waitFor(() => expect(view.location().pathname).toBe('/runs/110'))
    expect(await screen.findByRole('heading', { level: 1, name: /Run #110/ })).toBeInTheDocument()
  })
})

describe('Run again', () => {
  it('rebuilds the selection from the step legs when the run has none', async () => {
    const run = moveStoredRun(runIds.invalidated, 'invalidated')
    delete run.selection
    const view = renderRun(runIds.invalidated, adminMe)
    await userEvent.click(await screen.findByRole('button', { name: 'Run again' }))
    await waitFor(() => expect(view.location().pathname).toBe('/runs/110'))
    const request = requests.find((seen) => seen.method === 'POST' && seen.path === `/api/v1/jobs/${run.job_id}/runs`)!
    const body = request.body as { selection: Record<string, { version: string; services?: Record<string, string> }> }
    const groups = Object.values(body.selection)
    expect(groups.length).toBeGreaterThan(0)
    expect(groups[0]!.services).toEqual({ billing: expect.any(String) })
    expect(request.body).toEqual({ environment: run.environment, selection: selectionToRepeat({ ...run, selection: undefined }), start: true })
  })
})

describe('Run again with a config branch', () => {
  it('plans again from the same env config branch the run was made with', async () => {
    const run = moveStoredRun(runIds.invalidated, 'invalidated')
    run.selection = { billing: { version: '2.4.0', config_branch: 'hotfix/env', services: { billing: '' } } }
    const view = renderRun(runIds.invalidated, adminMe)
    await userEvent.click(await screen.findByRole('button', { name: 'Run again' }))
    await waitFor(() => expect(view.location().pathname).toBe('/runs/110'))
    const request = requests.find((seen) => seen.method === 'POST' && seen.path === `/api/v1/jobs/${run.job_id}/runs`)!
    expect(request.body).toEqual({ environment: run.environment, selection: run.selection, start: true })
  })
})

describe('Restore dialog text', () => {
  it('says the restore starts now when no approval is needed', async () => {
    storedRun(runIds.succeeded).approval_required = false
    renderRun(runIds.succeeded, adminMe)
    await userEvent.click(await screen.findByRole('button', { name: 'Restore' }))
    expect(await screen.findByRole('dialog')).toHaveTextContent('starts the restore now. Nothing waits for a second click.')
  })

  it('says the restore waits for approval when the run needed it', async () => {
    storedRun(runIds.succeeded).approval_required = true
    renderRun(runIds.succeeded, adminMe)
    await userEvent.click(await screen.findByRole('button', { name: 'Restore' }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveTextContent('It waits for approval before it starts.')
    expect(dialog).not.toHaveTextContent('Nothing waits for a second click')
  })
})

describe('Restore', () => {
  it('lists the services that go back, then creates the restore run and goes to it', async () => {
    const view = renderRun(runIds.succeeded, adminMe)
    await userEvent.click(await screen.findByRole('button', { name: 'Restore' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText(/backend-api/)).toBeInTheDocument()
    expect(posts('/restore')).toHaveLength(0)
    await userEvent.click(within(dialog).getByRole('button', { name: 'Restore now' }))
    await waitFor(() => expect(posts('/restore')).toHaveLength(1))
    expect(posts('/restore')[0]!.body).toEqual({ start: true })
    await waitFor(() => expect(view.location().pathname).toBe('/runs/110'))
    expect(await screen.findByTestId('run-lead')).toBeInTheDocument()
  })
})

describe('the cross-account rule refusing an action', () => {
  const refusal = 'this job changes AWS account 222222222222 (step "publish"), and you may not run jobs in prod-b there'

  it('shows Start for the same planned run without a refusal (control: the plan loads in this setup)', async () => {
    moveStoredRun(runIds.planned, 'planned', { requested_by: adminMe.id, foreign_refusals: { start: '', rerun: '', run_again: '', restore: '' } })
    renderRun(runIds.planned, adminMe)
    expect(await screen.findByRole('button', { name: 'Start' })).toBeInTheDocument()
  })

  it('hides Start and says why when the cross-account rule refuses it', async () => {
    moveStoredRun(runIds.planned, 'planned', { requested_by: adminMe.id, foreign_refusals: { start: refusal, rerun: '', run_again: '', restore: '' } })
    renderRun(runIds.planned, adminMe)
    expect(await screen.findByText(refusal)).toBeInTheDocument()
    await waitFor(() => expect(requests.find((request) => request.path.endsWith('/plan'))?.status).toBe(200))
    expect(screen.queryByRole('button', { name: 'Start' })).not.toBeInTheDocument()
  })

  it('hides Re-run failed and says why when the cross-account rule refuses it', async () => {
    moveStoredRun(runIds.partiallySucceeded, 'failed', { foreign_refusals: { start: '', rerun: refusal, run_again: '', restore: '' } })
    renderRun(runIds.partiallySucceeded, adminMe)
    expect(await screen.findByText(refusal)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Re-run failed' })).not.toBeInTheDocument()
  })

  it('hides Restore and says why when the cross-account rule refuses it', async () => {
    moveStoredRun(runIds.succeeded, 'succeeded', { foreign_refusals: { start: '', rerun: '', run_again: '', restore: refusal } })
    renderRun(runIds.succeeded, adminMe)
    expect(await screen.findByText(refusal)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Restore' })).not.toBeInTheDocument()
  })

  it('hides Run again and says why when the cross-account rule refuses it', async () => {
    moveStoredRun(runIds.waitingApproval, 'expired', { foreign_refusals: { start: '', rerun: '', run_again: refusal, restore: '' } })
    renderRun(runIds.waitingApproval, adminMe)
    expect(await screen.findByText(refusal)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Run again' })).not.toBeInTheDocument()
  })
})

describe('Re-run failed after an automatic restore', () => {
  const hint = /updates only the services that failed/

  it('warns that the environment would be left mixed, and says to start a full run', async () => {
    const run = storedRun(runIds.partiallySucceeded)
    Object.assign(run, { automatic_restore_run: 301 })
    renderRun(runIds.partiallySucceeded, adminMe)
    await screen.findByRole('button', { name: 'Re-run failed' })
    expect(await screen.findByText(hint)).toHaveTextContent('start a full run of the job instead')
  })

  it('says nothing for a run without an automatic restore', async () => {
    renderRun(runIds.partiallySucceeded, adminMe)
    await screen.findByRole('button', { name: 'Re-run failed' })
    expect(screen.queryByText(hint)).not.toBeInTheDocument()
  })
})

describe('Explain failure', () => {
  const assistant = (visible: boolean, open = vi.fn(), featuresOff: string[] = []): AssistantApi => ({
    status: featuresOff.length > 0 ? { ...assistantStatusFixture, features_off: featuresOff } : undefined,
    visible,
    open,
    setPage: () => {},
    focus: null,
    setFocus: () => {},
  })
  const renderWith = async (id: number, me: Me, api: AssistantApi) => {
    renderApp(
      <AssistantContext.Provider value={api}>
        <RunActions run={storedRun(id)} reload={() => {}} />
      </AssistantContext.Provider>,
      { me },
    )
    await waitFor(() => expect(screen.queryByText('Loading your session')).not.toBeInTheDocument())
  }

  it('draws nothing when the assistant is not visible', async () => {
    moveStoredRun(runIds.partiallySucceeded, 'failed')
    await renderWith(runIds.partiallySucceeded, adminMe, assistant(false))
    expect(screen.queryByRole('button', { name: S.explainFailure })).not.toBeInTheDocument()
  })

  it('hides it when an admin turned off explain_failure', async () => {
    moveStoredRun(runIds.partiallySucceeded, 'failed')
    await renderWith(runIds.partiallySucceeded, adminMe, assistant(true, vi.fn(), ['explain_failure']))
    expect(screen.queryByRole('button', { name: S.explainFailure })).not.toBeInTheDocument()
  })

  it('shows the button on a failed run', async () => {
    moveStoredRun(runIds.partiallySucceeded, 'failed')
    await renderWith(runIds.partiallySucceeded, adminMe, assistant(true))
    expect(await screen.findByRole('button', { name: S.explainFailure })).toBeInTheDocument()
  })

  it('shows the button on a partially succeeded run', async () => {
    await renderWith(runIds.partiallySucceeded, adminMe, assistant(true))
    expect(screen.getByRole('button', { name: S.explainFailure })).toBeInTheDocument()
  })

  it('hides it on a successful run', async () => {
    await renderWith(runIds.succeeded, adminMe, assistant(true))
    expect(screen.queryByRole('button', { name: S.explainFailure })).not.toBeInTheDocument()
  })

  it('hides it without use_assistant on the run label', async () => {
    moveStoredRun(runIds.partiallySucceeded, 'failed')
    await renderWith(runIds.partiallySucceeded, viewerMe, assistant(true))
    expect(screen.queryByRole('button', { name: S.explainFailure })).not.toBeInTheDocument()
  })

  it('click opens explain_failure for this run', async () => {
    moveStoredRun(runIds.partiallySucceeded, 'failed')
    const open = vi.fn()
    const run = storedRun(runIds.partiallySucceeded)
    await renderWith(runIds.partiallySucceeded, adminMe, assistant(true, open))
    await userEvent.click(screen.getByRole('button', { name: S.explainFailure }))
    expect(open).toHaveBeenCalledWith({
      task: 'explain_failure',
      context: { page: 'run', run_id: run.id, job_id: run.job_source_id, environment: run.environment },
    })
  })
  describe('What changed', () => {
    it('shows the button beside Explain failure on a failed run', async () => {
      moveStoredRun(runIds.partiallySucceeded, 'failed')
      await renderWith(runIds.partiallySucceeded, adminMe, assistant(true))
      expect(await screen.findByRole('button', { name: S.whatChanged })).toBeInTheDocument()
      expect(screen.getByRole('button', { name: S.explainFailure })).toBeInTheDocument()
    })

    it('shows the button on a partially succeeded run', async () => {
      await renderWith(runIds.partiallySucceeded, adminMe, assistant(true))
      expect(screen.getByRole('button', { name: S.whatChanged })).toBeInTheDocument()
    })

    it('hides it on a successful run', async () => {
      await renderWith(runIds.succeeded, adminMe, assistant(true))
      expect(screen.queryByRole('button', { name: S.whatChanged })).not.toBeInTheDocument()
    })

    it('hides it when the assistant is not visible', async () => {
      await renderWith(runIds.partiallySucceeded, adminMe, assistant(false))
      expect(screen.queryByRole('button', { name: S.whatChanged })).not.toBeInTheDocument()
    })

    it('hides it without use_assistant on the run label', async () => {
      moveStoredRun(runIds.partiallySucceeded, 'failed')
      await renderWith(runIds.partiallySucceeded, viewerMe, assistant(true))
      expect(screen.queryByRole('button', { name: S.whatChanged })).not.toBeInTheDocument()
    })

    it('click opens what_changed for this run', async () => {
      moveStoredRun(runIds.partiallySucceeded, 'failed')
      const open = vi.fn()
      const run = storedRun(runIds.partiallySucceeded)
      await renderWith(runIds.partiallySucceeded, adminMe, assistant(true, open))
      await userEvent.click(screen.getByRole('button', { name: S.whatChanged }))
      expect(open).toHaveBeenCalledWith({
        task: 'what_changed',
        context: { page: 'run', run_id: run.id, job_id: run.job_source_id, environment: run.environment },
      })
    })
  })
})

describe('Why is it waiting?', () => {
  const assistant = (visible: boolean, open = vi.fn(), featuresOff: string[] = []): AssistantApi => ({
    status: featuresOff.length > 0 ? { ...assistantStatusFixture, features_off: featuresOff } : undefined,
    visible,
    open,
    setPage: () => {},
    focus: null,
    setFocus: () => {},
  })
  const renderWith = async (id: number, me: Me, api: AssistantApi) => {
    renderApp(
      <AssistantContext.Provider value={api}>
        <RunActions run={storedRun(id)} reload={() => {}} />
      </AssistantContext.Provider>,
      { me },
    )
    await waitFor(() => expect(screen.queryByText('Loading your session')).not.toBeInTheDocument())
  }
  const states = ['resolving', 'queued', 'waiting_approval', 'running', 'cancelling', 'needs_reconciliation'] as const

  it.each(states)('is offered on a run in %s', async (state) => {
    moveStoredRun(runIds.running, state)
    await renderWith(runIds.running, adminMe, assistant(true))
    expect(await screen.findByRole('button', { name: S.explainStuck })).toBeInTheDocument()
  })

  it.each(['planned', 'succeeded', 'failed', 'cancelled', 'rejected', 'expired'] as const)('is not offered on a run in %s', async (state) => {
    moveStoredRun(runIds.running, state)
    await renderWith(runIds.running, adminMe, assistant(true))
    expect(screen.queryByRole('button', { name: S.explainStuck })).not.toBeInTheDocument()
  })

  it('draws nothing when the assistant is not visible', async () => {
    moveStoredRun(runIds.running, 'running')
    await renderWith(runIds.running, adminMe, assistant(false))
    expect(screen.queryByRole('button', { name: S.explainStuck })).not.toBeInTheDocument()
  })

  it('is hidden when an admin turned off explain_stuck', async () => {
    moveStoredRun(runIds.running, 'running')
    await renderWith(runIds.running, adminMe, assistant(true, vi.fn(), ['explain_stuck']))
    expect(screen.queryByRole('button', { name: S.explainStuck })).not.toBeInTheDocument()
  })

  it('is hidden without use_assistant on the run label', async () => {
    moveStoredRun(runIds.running, 'running')
    await renderWith(runIds.running, viewerMe, assistant(true))
    expect(screen.queryByRole('button', { name: S.explainStuck })).not.toBeInTheDocument()
  })

  it('click opens explain_stuck for this run', async () => {
    moveStoredRun(runIds.running, 'queued')
    const open = vi.fn()
    const run = storedRun(runIds.running)
    await renderWith(runIds.running, adminMe, assistant(true, open))
    await userEvent.click(await screen.findByRole('button', { name: S.explainStuck }))
    expect(open).toHaveBeenCalledWith({
      task: 'explain_stuck',
      context: { page: 'run', run_id: run.id, job_id: run.job_source_id, environment: run.environment },
    })
  })
})

describe('Check deploy', () => {
  const assistant = (visible: boolean, open = vi.fn(), featuresOff: string[] = []): AssistantApi => ({
    status: featuresOff.length > 0 ? { ...assistantStatusFixture, features_off: featuresOff } : undefined,
    visible,
    open,
    setPage: () => {},
    focus: null,
    setFocus: () => {},
  })
  const renderWith = async (id: number, me: Me, api: AssistantApi) => {
    renderApp(
      <AssistantContext.Provider value={api}>
        <RunActions run={storedRun(id)} reload={() => {}} />
      </AssistantContext.Provider>,
      { me },
    )
    await waitFor(() => expect(screen.queryByText('Loading your session')).not.toBeInTheDocument())
  }
  const button = () => screen.queryByRole('button', { name: S.checkDeploy })

  it.each(['running', 'failed', 'partially_succeeded', 'succeeded'] as const)('is offered on a %s deploy run', async (state) => {
    moveStoredRun(runIds.partiallySucceeded, state)
    await renderWith(runIds.partiallySucceeded, adminMe, assistant(true))
    expect(button()).toBeInTheDocument()
  })

  it.each(['planned', 'waiting_approval', 'queued', 'cancelled'] as const)('is not offered on a %s run', async (state) => {
    moveStoredRun(runIds.partiallySucceeded, state)
    await renderWith(runIds.partiallySucceeded, adminMe, assistant(true))
    expect(button()).not.toBeInTheDocument()
  })

  it('is not offered on a run with no ECS or Lambda deploy step', async () => {
    moveStoredRun(runIds.partiallySucceeded, 'failed', { steps: storedRun(runIds.partiallySucceeded).steps.filter((step) => step.use === 'copy-config') })
    await renderWith(runIds.partiallySucceeded, adminMe, assistant(true))
    expect(button()).not.toBeInTheDocument()
  })

  it('is offered on a run with a Lambda deploy step', async () => {
    const run = storedRun(runIds.partiallySucceeded)
    moveStoredRun(runIds.partiallySucceeded, 'failed', { steps: run.steps.map((step) => (step.use === 'ecs-deploy' ? { ...step, use: 'lambda-deploy' } : step)) })
    await renderWith(runIds.partiallySucceeded, adminMe, assistant(true))
    expect(button()).toBeInTheDocument()
  })

  it('is hidden when an admin turned check_deploy off or its tools are off', async () => {
    await renderWith(runIds.partiallySucceeded, adminMe, assistant(true, vi.fn(), ['check_deploy']))
    expect(button()).not.toBeInTheDocument()
  })

  it('is hidden when the assistant is not visible', async () => {
    await renderWith(runIds.partiallySucceeded, adminMe, assistant(false))
    expect(button()).not.toBeInTheDocument()
  })

  it('is hidden without use_assistant on the run label', async () => {
    await renderWith(runIds.partiallySucceeded, viewerMe, assistant(true))
    expect(button()).not.toBeInTheDocument()
  })

  it('click opens check_deploy for this run', async () => {
    const open = vi.fn()
    const run = storedRun(runIds.partiallySucceeded)
    await renderWith(runIds.partiallySucceeded, adminMe, assistant(true, open))
    await userEvent.click(button()!)
    expect(open).toHaveBeenCalledWith({
      task: 'check_deploy',
      context: { page: 'run', run_id: run.id, job_id: run.job_source_id, environment: run.environment },
    })
  })
})
