import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'
import { Route, Routes } from 'react-router-dom'
import { jobManagerMe, mockState, server, viewerMe } from '../../test/server'
import { renderApp } from '../../test/render'
import type { Trigger, TriggerDetail } from '../../api/types'
import { JobPage } from './JobPage'

const base: Trigger = {
  id: null, name: 'new-backend', on: 'new-version', group: 'backends', match: '^1\\.\\d+$', environment: 'dev-01', label: 'dev', secret: '',
  allow_approval: false, inputs: {}, state: 'off', off_reason: '', pause_reason: '', owner_id: null, owner_name: '', fire_url: '',
  next_look_at: null, poll_error: '', pending_version: '', last_firing: null, can_enable: true, can_manage: false,
}

function serve(triggers: Trigger[], firings: TriggerDetail['firings'] = []) {
  const current = triggers.map((trigger) => ({ ...trigger }))
  server.use(
    http.get('/api/v1/jobs/:id/triggers', () => HttpResponse.json({ triggers: current })),
    http.get('/api/v1/jobs/:id/triggers/:name', ({ params }) =>
      HttpResponse.json({ ...current.find((trigger) => trigger.name === params.name), firings }),
    ),
    ...(['pause', 'resume', 'disable'] as const).map((action) =>
      http.post(`/api/v1/jobs/:id/triggers/:name/${action}`, ({ params }) => {
        const trigger = current.find((candidate) => candidate.name === params.name)!
        trigger.state = { pause: 'paused', resume: 'active', disable: 'off' }[action] as Trigger['state']
        if (action === 'pause') trigger.pause_reason = 'paused by a person'
        return HttpResponse.json({ ...trigger, firings: [] })
      }),
    ),
    http.post('/api/v1/jobs/:id/triggers/:name/enable', ({ params }) => {
      const trigger = current.find((candidate) => candidate.name === params.name)!
      Object.assign(trigger, { id: 7, state: 'active', owner_name: 'Dana Levi', can_manage: true })
      return HttpResponse.json({ ...trigger, firings: [] })
    }),
  )
}

function open(me = jobManagerMe) {
  const job = mockState().jobs[0]!
  job.definition!.triggers = [{ name: 'new-backend', on: 'new-version', group: 'backends', environment: 'dev-01' }]
  return renderApp(
    <Routes>
      <Route path="/jobs/:id" element={<JobPage />} />
    </Routes>,
    { route: `/jobs/${job.job_id}?tab=triggers`, me },
  )
}

describe('the Triggers tab', () => {
  it('only exists for a job whose file declares triggers', async () => {
    renderApp(
      <Routes>
        <Route path="/jobs/:id" element={<JobPage />} />
      </Routes>,
      { route: `/jobs/${mockState().jobs[0]!.job_id}`, me: jobManagerMe },
    )
    await screen.findByRole('tab', { name: 'History' })
    expect(screen.queryByRole('tab', { name: 'Triggers' })).not.toBeInTheDocument()
  })

  it('says a trigger does nothing until it is switched on, and switches it on as the person', async () => {
    serve([base])
    open()
    const card = await screen.findByLabelText('new-backend')
    expect(within(card).getByText('Off')).toBeInTheDocument()
    expect(within(card).getByText(/Nothing starts a run until someone switches it on/)).toBeInTheDocument()
    await userEvent.click(within(card).getByRole('button', { name: 'Switch on' }))
    expect(await within(card).findByText('On')).toBeInTheDocument()
    expect(within(card).getByText(/Owner: Dana Levi\. Its runs are started as them\./)).toBeInTheDocument()
  })

  it('disables Switch on for someone who may not run the job there', async () => {
    serve([{ ...base, can_enable: false }])
    open(viewerMe)
    const card = await screen.findByLabelText('new-backend')
    expect(within(card).getByRole('button', { name: 'Switch on' })).toBeDisabled()
  })

  it('shows why a changed trigger is off, the webhook address, an error and the last 20 firings', async () => {
    serve(
      [
        { ...base, state: 'off', off_reason: "the trigger's definition changed in the job's file; switch it on again to accept the change", id: 7 },
        {
          ...base, id: 9, name: 'from-pipeline', on: 'webhook', secret: 'pipeline_hook_key', state: 'active', owner_name: 'Dana Levi', can_manage: true,
          fire_url: 'https://yum.example/api/v1/triggers/9/fire', poll_error: 'the versions of api could not be listed: AccessDenied',
        },
      ],
      [{ outcome: 'refused', reason: 'the owner is no longer allowed to run this job here', detail: 'version 1.0.2', fired_at: '2026-12-04T10:00:00Z', run_id: null }],
    )
    open()
    const changed = await screen.findByLabelText('new-backend')
    expect(within(changed).getByText(/definition changed/)).toBeInTheDocument()
    const hook = screen.getByLabelText('from-pipeline')
    expect(within(hook).getByText(/POST https:\/\/yum.example\/api\/v1\/triggers\/9\/fire/)).toBeInTheDocument()
    expect(within(hook).getByText(/AccessDenied/)).toBeInTheDocument()
    await userEvent.click(within(hook).getByRole('button', { name: 'Last 20 firings' }))
    expect(await within(hook).findByText(/Refused version 1.0.2: the owner is no longer allowed/)).toBeInTheDocument()
  })

  it('pauses, resumes and switches off a trigger its manager owns', async () => {
    serve([{ ...base, id: 7, state: 'active', owner_name: 'Dana Levi', can_manage: true }])
    open()
    const card = await screen.findByLabelText('new-backend')
    await userEvent.click(within(card).getByRole('button', { name: 'Pause' }))
    expect(await within(card).findByText('Paused (paused by a person)')).toBeInTheDocument()
    await userEvent.click(within(card).getByRole('button', { name: 'Resume' }))
    expect(await within(card).findByText('On')).toBeInTheDocument()
    await userEvent.click(within(card).getByRole('button', { name: 'Switch off' }))
    expect(await within(card).findByText('Off')).toBeInTheDocument()
    expect(within(card).getByRole('button', { name: 'Switch on' })).toBeEnabled()
  })

  it('offers no pause or switch off to someone who may not manage the trigger', async () => {
    serve([{ ...base, id: 7, state: 'active', owner_name: 'Dana Levi', can_manage: false, can_enable: false }])
    open(viewerMe)
    const card = await screen.findByLabelText('new-backend')
    for (const name of ['Pause', 'Resume', 'Switch off']) {
      expect(within(card).queryByRole('button', { name })).not.toBeInTheDocument()
    }
  })
})
