import { act, screen, waitFor, within } from '@testing-library/react'
import { Route, Routes } from 'react-router-dom'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { adminMe, eventSources, failNext, mockState, qaMe, requests, runIds, viewerMe } from '../../test/server'
import type { AssistantCitation } from '../../api/types'
import { AssistantContext, type AssistantApi } from '../assistant/context'
import { renderApp } from '../../test/render'
import { RunPage } from './RunPage'
import { actionNames, moveStoredRun, renderRun, storedRun } from './runTestUtils'

const lead = () => screen.findByTestId('run-lead')

describe('the run page header', () => {
  it('shows the crumbs, the title with its status and the facts row', async () => {
    renderRun(runIds.partiallySucceeded)
    expect(await screen.findByRole('heading', { level: 1, name: /Run #105/ })).toHaveTextContent('Failed')
    const crumbs = screen.getByRole('navigation', { name: 'Breadcrumb' })
    expect(within(crumbs).getByRole('link', { name: 'Jobs' })).toHaveAttribute('href', '/jobs')
    const facts = screen.getByText('Environment').closest('dl') as HTMLElement
    expect(within(facts).getByText('hetzner-02')).toBeInTheDocument()
    expect(within(facts).getByText('Dana Levi')).toBeInTheDocument()
    expect(within(facts).getByText('via web')).toBeInTheDocument()
    expect(within(facts).getByText('7m 30s')).toBeInTheDocument()
    expect(within(facts).getByRole('img', { name: /services/ })).toBeInTheDocument()
  })

  it('says a scheduled run was started by its schedule, owned by the person it ran as, with a link', async () => {
    const run = storedRun(runIds.partiallySucceeded)
    Object.assign(run, { via: 'schedule', schedule_id: 1, schedule_name: 'Weekday evening backend', requested_by_name: 'Noa Peretz' })
    renderRun(runIds.partiallySucceeded)
    await screen.findByRole('heading', { level: 1, name: /Run #105/ })
    const facts = screen.getByText('Environment').closest('dl') as HTMLElement
    expect(within(facts).getByRole('link', { name: 'Weekday evening backend' })).toHaveAttribute('href', '/schedules/1')
    expect(facts).toHaveTextContent('Started by schedule Weekday evening backend, owned by Noa Peretz')
    // The schedule belongs to Dana now, but the run ran as the person it names.
    expect(facts).not.toHaveTextContent('Dana Levi, owned')
  })

  it('says why the automatic restore was not made, for a run that partly failed too', async () => {
    const run = storedRun(runIds.partiallySucceeded)
    Object.assign(run, { restore_note: 'Could not restore automatically: the person who asked for the run is disabled' })
    renderRun(runIds.partiallySucceeded)
    expect(await lead()).toHaveTextContent('Could not restore automatically: the person who asked for the run is disabled')
  })

  it.each([
    [
      'says the failure steps are running while a failed run keeps its locks',
      { failure_steps_started_at: '2026-01-01T10:00:00Z' },
      'Running the steps for a run that failed or partly failed',
    ],
    [
      'says the steps for a finished run are running while the on_success or always steps run',
      { success_steps_started_at: '2026-01-01T10:00:00Z' },
      'Running the steps for a finished run',
    ],
    [
      'keeps the finished-run wording for the always steps that follow the failure steps',
      { failure_steps_started_at: '2026-01-01T10:00:00Z', always_steps_started_at: '2026-01-01T10:05:00Z' },
      'Running the steps for a finished run',
    ],
  ])('%s', async (_name, started, sentence) => {
    moveStoredRun(runIds.running, 'running', { ...started, wait_reason: '' })
    renderRun(runIds.running)
    expect(await lead()).toHaveTextContent(sentence)
  })

  it('says which step failed afterwards, and that the always steps did not run after a cancel', async () => {
    const run = storedRun(runIds.partiallySucceeded)
    Object.assign(run, { end_reason: 'some steps did not succeed Also failed afterwards: cron-on The always steps did not run: the run was cancelled.' })
    renderRun(runIds.partiallySucceeded)
    expect(await lead()).toHaveTextContent('Also failed afterwards: cron-on The always steps did not run: the run was cancelled.')
  })

  it('says "service" in the singular for a run of one service', async () => {
    const run = storedRun(runIds.partiallySucceeded)
    const failedService = run.legs.find((leg) => leg.state === 'failed')?.service
    run.legs = run.legs.filter((leg) => leg.service === failedService)
    renderRun(runIds.partiallySucceeded)
    expect(await lead()).toHaveTextContent(/^Failed, 0 of 1 service updated$/)
    const facts = screen.getByText('Environment').closest('dl') as HTMLElement
    expect(within(facts).getByText('1 service, 0 updated')).toBeInTheDocument()
  })

  it('says the run cannot be found for an unknown id', async () => {
    renderRun(999)
    expect(await screen.findByText(/Run not found|not found/i)).toBeInTheDocument()
  })
})

describe('the sentence that says where the run stands', () => {
  it.each([
    ['planned', runIds.planned, undefined, {}, 'Review the plan, then start'],
    ['resolving', runIds.planned, 'resolving', {}, 'Planning: reading current versions and config'],
    ['waiting for approval, with the expiry', runIds.waitingApproval, undefined, {}, /Waiting for approval, expires/],
    [
      'queued behind a freeze, in the server words',
      runIds.running,
      'queued',
      { wait_reason: 'Frozen: Quarter-end change freeze, until 30 Nov' },
      'Frozen: Quarter-end change freeze, until 30 Nov',
    ],
    [
      'cancelling',
      runIds.running,
      'cancelling',
      { cancel_requested: true },
      'Cancelling: waiting for services already rolling to finish',
    ],
  ] as [string, number, string | undefined, Record<string, unknown>, string | RegExp][])('%s', async (_name, id, state, overrides, sentence) => {
    if (state) moveStoredRun(id, state as never, overrides)
    renderRun(id)
    expect(await lead()).toHaveTextContent(sentence)
  })

  it('queued behind another run, with a link to it', async () => {
    moveStoredRun(runIds.running, 'queued', { wait_reason: 'Waiting for run #105 to finish' })
    renderRun(runIds.running)
    const link = await within(await lead()).findByRole('link', { name: 'run #105' })
    expect(link).toHaveAttribute('href', '/runs/105')
    expect(await lead()).toHaveTextContent('Waiting for run #105 to finish')
  })

  it('running counts services updated so far', async () => {
    renderRun(runIds.running)
    expect(await lead()).toHaveTextContent('0 of 2 services updated so far')
  })

  it('needs reconciliation counts the unconfirmed outcomes', async () => {
    renderRun(runIds.needsReconciliation)
    expect(await lead()).toHaveTextContent('2 outcomes could not be confirmed. Its services stay locked until they are resolved')
  })

  it('succeeded', async () => {
    renderRun(runIds.succeeded)
    expect(await lead()).toHaveTextContent(/^All \d+ services? updated$/)
  })

  it('partially succeeded', async () => {
    renderRun(runIds.partiallySucceeded)
    expect(await lead()).toHaveTextContent('Failed, 1 of 2 services updated')
    expect(document.body).not.toHaveTextContent(/partly succeeded/i)
  })

  it('cancelled with the engine default reason says no more than the state, plus how much was updated', async () => {
    moveStoredRun(runIds.partiallySucceeded, 'cancelled', { end_reason: "cancelled at a person's request" })
    renderRun(runIds.partiallySucceeded)
    expect((await lead()).textContent).toBe('Cancelled. 1 service had already been updated')
  })

  it('cancelled keeps a more specific reason (the server does not say who cancelled)', async () => {
    moveStoredRun(runIds.partiallySucceeded, 'cancelled', { end_reason: 'the deploy window closed' })
    renderRun(runIds.partiallySucceeded)
    expect((await lead()).textContent).toBe('Cancelled. The deploy window closed. 1 service had already been updated')
  })

  it('invalidated gives the detail', async () => {
    renderRun(runIds.invalidated)
    expect(await lead()).toHaveTextContent('The targets changed after this plan was made. Billing changed after the plan was made')
  })

  it('invalidated with the engine default reason shows the fixed sentence only', async () => {
    moveStoredRun(runIds.invalidated, 'invalidated', { end_reason: 'the targets changed since the plan was made, so nothing was run' })
    renderRun(runIds.invalidated)
    expect((await lead()).textContent).toBe('The targets changed after this plan was made')
  })

  it('rejected says who and when, from the engine reason', async () => {
    moveStoredRun(runIds.waitingApproval, 'rejected', { end_reason: 'rejected by Dana Levi', state_changed_at: '2026-11-27T11:55:00Z' })
    renderRun(runIds.waitingApproval)
    expect(await lead()).toHaveTextContent(/^Rejected by Dana Levi .+ ago$/)
  })

  it('expired says why and when, from the engine reason', async () => {
    moveStoredRun(runIds.planned, 'expired', { end_reason: 'nobody started the plan within 1h0m0s', state_changed_at: '2026-11-27T11:55:00Z' })
    renderRun(runIds.planned)
    expect(await lead()).toHaveTextContent(/^Expired: nobody started the plan within 1h0m0s/)
  })
})

describe('what failed', () => {
  it('lists the failed item, its step and reason, and a line for the skipped steps', async () => {
    renderRun(runIds.partiallySucceeded)
    const panel = await screen.findByRole('region', { name: 'What failed' })
    const rows = within(panel).getAllByRole('row')
    expect(rows).toHaveLength(2)
    expect(within(rows[1]!).getByText('billing')).toBeInTheDocument()
    expect(within(rows[1]!).getByText('copy-config')).toBeInTheDocument()
    expect(within(rows[1]!).getByText(/does not exist \(NoSuchKey\)/)).toBeInTheDocument()
    expect(within(panel).getByText(/: deploy and verify were skipped/).textContent).toBe('billing: deploy and verify were skipped')
    const links = within(panel).getAllByRole('link', { name: 'billing' })
    expect(links).toHaveLength(2)
    for (const link of links) expect(link).toHaveAttribute('href', '/services/billing')
  })

  it('"Show its log" puts the service in the address, which is the console scope', async () => {
    const view = renderRun(runIds.partiallySucceeded)
    await userEvent.click(await screen.findByRole('button', { name: 'Show its log' }))
    expect(view.location().search).toBe('?service=billing')
  })

  it.each<[string, () => void]>([
    [
      'is not shown for a cancelled run with no failure and nothing skipped',
      async () => {
        const run = moveStoredRun(runIds.succeeded, 'cancelled', { end_reason: "cancelled at a person's request" })
        run.summary.failures = []
        renderRun(runIds.succeeded)
        await lead()
        expect(screen.queryByRole('region', { name: 'What failed' })).not.toBeInTheDocument()
      },
    ],
    [
      'is not shown for a run that succeeded',
      async () => {
        renderRun(runIds.succeeded)
        await lead()
        expect(screen.queryByRole('region', { name: 'What failed' })).not.toBeInTheDocument()
      },
    ],
  ])('%s', (_name, check) => check());

})

describe('watching a run change under the page', () => {
  it('swaps the buttons when a state event moves 103 from waiting approval to running', async () => {
    renderRun(runIds.waitingApproval)
    await waitFor(async () => expect(await actionNames()).toEqual(['Approve', 'Reject', 'Cancel']))
    const run = storedRun(runIds.waitingApproval)
    await waitFor(() => expect(eventSources.all.length).toBeGreaterThan(0))
    act(() => {
      eventSources.last()?.open()
      eventSources.last()?.emit('state', {
        id: run.id,
        state: 'running',
        wait_reason: '',
        end_reason: '',
        state_changed_at: '2026-11-27T12:01:00Z',
        started_at: '2026-11-27T12:01:00Z',
        finished_at: null,
        cancel_requested: false,
        legs: run.legs,
        locks: run.locks ?? [],
        summary: run.summary,
      })
    })
    await waitFor(async () => expect(await actionNames()).toEqual(['Cancel']))
  })
})

describe('who can see logs', () => {
  it('reads the log for an admin', async () => {
    renderRun(runIds.succeeded, adminMe)
    await lead()
    await waitFor(() => expect(requests.some((request) => request.path.endsWith('/log'))).toBe(true))
  })

  it('does not read a prod run log for a person with logs in dev only', async () => {
    renderRun(runIds.waitingApproval, qaMe)
    await lead()
    expect(requests.filter((request) => request.path.endsWith('/log'))).toEqual([])
  })
})

describe('when the log or the live updates fail', () => {
  it('says the log could not be read in the console, never "No log lines yet", and Retry reads it again', async () => {
    failNext('GET', `/api/v1/runs/${runIds.succeeded}/log`, 500, 'internal', 'log store down')
    renderRun(runIds.succeeded, adminMe)
    const consolePanel = await screen.findByRole('region', { name: 'Console' })
    expect(await within(consolePanel).findByRole('alert')).toHaveTextContent('The log could not be read completely: log store down')
    expect(within(consolePanel).queryByText('No log lines yet')).not.toBeInTheDocument()
    await userEvent.click(within(consolePanel).getByRole('button', { name: 'Retry' }))
    await waitFor(() => expect(within(consolePanel).queryByRole('alert')).not.toBeInTheDocument())
    expect(consolePanel.querySelectorAll('.con-ln').length).toBeGreaterThan(0)
  })

  it('stops saying the run is live when the stream is refused later, and labels the state as the last known', async () => {
    renderRun(runIds.running, adminMe)
    await waitFor(() => expect(eventSources.all.length).toBeGreaterThan(0))
    const stream = eventSources.last()!
    act(() => stream.open())
    failNext('GET', `/api/v1/runs/${runIds.running}`, 403, 'forbidden', 'You may not view this run')
    act(() => stream.fail())
    const note = await screen.findByTestId('live-stopped', undefined, { timeout: 5000 })
    expect(note).toHaveTextContent('Live updates stopped: You may not view this run')
    expect(note).toHaveTextContent('last known state')
    expect(screen.getAllByText(/Live updates stopped/)).toHaveLength(1)
    expect(screen.getByTestId('run-lead')).toBeInTheDocument()
  })
})

describe('the plan of a run that is still being planned', () => {
  it('appears on its own once the run leaves resolving, for a person who cannot start it', async () => {
    const plan = mockState().plans[runIds.planned]!
    delete mockState().plans[runIds.planned]
    moveStoredRun(runIds.planned, 'resolving')
    renderRun(runIds.planned, viewerMe)
    expect(await screen.findByText(/Loading plan/)).toBeInTheDocument()
    mockState().plans[runIds.planned] = plan
    const run = moveStoredRun(runIds.planned, 'planned')
    await waitFor(() => expect(eventSources.all.length).toBeGreaterThan(0))
    act(() => {
      eventSources.last()?.open()
      eventSources.last()?.emit('state', {
        id: run.id,
        state: 'planned',
        wait_reason: '',
        end_reason: '',
        state_changed_at: '2026-11-27T12:01:00Z',
        started_at: null,
        finished_at: null,
        cancel_requested: false,
        legs: run.legs,
        locks: run.locks ?? [],
        summary: run.summary,
      })
    })
    expect(await screen.findByRole('table', { name: 'Plan' })).toBeInTheDocument()
  })

  it('says the run has no plan once it is final and none was made', async () => {
    delete mockState().plans[runIds.succeeded]
    renderRun(runIds.succeeded, viewerMe)
    expect(await screen.findByText('This run has no plan.')).toBeInTheDocument()
    expect(screen.queryByText(/Loading plan/)).not.toBeInTheDocument()
  })
})

describe('RunPage progress view', () => {
  const view = () => screen.getByRole('group', { name: 'Progress view' })

  it('opens By step on the first step that needs attention when the address names nothing', async () => {
    renderRun(runIds.partiallySucceeded)
    expect(await within(await screen.findByRole('group', { name: 'Progress view' })).findByRole('button', { name: 'By step' })).toHaveAttribute('aria-pressed', 'true')
    const steps = screen.getByRole('list', { name: 'Steps in run order' })
    expect(within(steps).getByRole('button', { name: /copy-config/ })).toHaveAttribute('aria-current', 'true')
  })

  it('opens the full log when the address asks for it, and Full log keeps it there', async () => {
    renderRun(runIds.partiallySucceeded, undefined, '?view=log')
    expect(await within(await screen.findByRole('group', { name: 'Progress view' })).findByRole('button', { name: 'Full log' })).toHaveAttribute('aria-pressed', 'true')
    await userEvent.click(within(view()).getByRole('button', { name: 'By step' }))
    expect(within(view()).getByRole('button', { name: 'By step' })).toHaveAttribute('aria-pressed', 'true')
    await userEvent.click(within(view()).getByRole('button', { name: 'Full log' }))
    expect(within(view()).getByRole('button', { name: 'Full log' })).toHaveAttribute('aria-pressed', 'true')
  })
})

describe('a webhook that was not delivered', () => {
  it.each<[string, () => void]>([
    [
      'says so with the reason, and says nothing for a run whose webhook arrived',
      async () => {
        moveStoredRun(runIds.partiallySucceeded, 'failed', { webhook_failure: 'HTTP 502' })
        renderRun(runIds.partiallySucceeded)
        expect(await screen.findByText('Webhook not delivered: HTTP 502')).toBeInTheDocument()
      },
    ],
    [
      'shows no note without a failure',
      async () => {
        renderRun(runIds.partiallySucceeded)
        await screen.findByRole('heading', { level: 1, name: /Run #105/ })
        expect(screen.queryByText(/Webhook not delivered/)).not.toBeInTheDocument()
      },
    ],
  ])('%s', (_name, check) => check());

})

describe('the run page and the assistant', () => {
  const assistant = (extra: Partial<AssistantApi> = {}): AssistantApi => ({
    status: undefined,
    visible: true,
    open: () => {},
    setPage: () => {},
    focus: null,
    setFocus: () => {},
    ...extra,
  })
  const renderWith = (api: AssistantApi, id: number) =>
    renderApp(
      <AssistantContext.Provider value={api}>
        <Routes>
          <Route path="/runs/:id" element={<RunPage />} />
        </Routes>
      </AssistantContext.Provider>,
      { route: `/runs/${id}` },
    )

  it('the run page reports its context to the assistant', async () => {
    const setPage = vi.fn()
    const run = storedRun(runIds.partiallySucceeded)
    renderWith(assistant({ setPage }), run.id)
    await screen.findByRole('heading', { level: 1, name: /Run #105/ })
    // The job's name goes with it for the panel's context chip; it stays in the browser.
    await waitFor(() => expect(setPage).toHaveBeenCalledWith({ page: 'run', run_id: run.id, job_id: undefined, environment: run.environment }, run.job_name))
  })

  it('a log citation switches the scope to its leg and marks the line', async () => {
    Element.prototype.scrollIntoView = vi.fn()
    const focus: AssistantCitation = { n: 1, handle: 'log:105:10504:2', kind: 'log', quote: 'NoSuchKey', run_id: runIds.partiallySucceeded, leg_id: 10504, seq: 2 }
    renderWith(assistant({ focus }), runIds.partiallySucceeded)
    const log = await screen.findByRole('log', { name: 'Log lines' })
    await waitFor(() => expect(screen.getByRole('region', { name: 'Console' })).toHaveTextContent('copy-config › billing'))
    await waitFor(() => expect(within(log).getByText(/NoSuchKey/).closest('.con-ln')).toHaveAttribute('aria-current', 'true'))
    Reflect.deleteProperty(Element.prototype, 'scrollIntoView')
  })

  it('a citation of another run changes nothing', async () => {
    const focus: AssistantCitation = { n: 1, handle: 'x', kind: 'log', quote: 'q', run_id: 999, leg_id: 10504, seq: 2 }
    renderWith(assistant({ focus }), runIds.partiallySucceeded)
    await screen.findByRole('log', { name: 'Log lines' })
    expect(document.querySelector('[aria-current="true"].con-ln')).toBeNull()
  })
})

describe('the emergency start on a queued run held outside its change window', () => {
  it('offers the emergency start box', async () => {
    moveStoredRun(runIds.running, 'queued', {
      wait_reason: 'Outside the change window',
      change_window: {
        governed: true,
        open: false,
        next_opens_at: null,
        windows: [{ id: 1, name: 'Business hours', description: 'Weekdays 09:00-16:00 Europe/Berlin' }],
      },
      emergency_start: null,
    })
    renderRun(runIds.running)
    expect(await screen.findByRole('button', { name: 'Emergency start' })).toBeInTheDocument()
  })
})
