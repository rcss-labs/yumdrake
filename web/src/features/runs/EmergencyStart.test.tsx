import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it, vi } from 'vitest'
import type { ChangeWindowStatus, EmergencyStart as EmergencyStartRequest, RunDetail } from '../../api/types'
import { runIds } from '../../test/fixtures'
import { adminMe, server } from '../../test/server'
import { renderApp } from '../../test/render'
import { EmergencyStart } from './EmergencyStart'
import { storedRun } from './runTestUtils'

const closed: ChangeWindowStatus = {
  governed: true,
  open: false,
  next_opens_at: null,
  windows: [{ id: 1, name: 'Business hours', description: 'Weekdays 09:00-16:00 Europe/Berlin' }],
}

function runWith(extra: Partial<RunDetail> = {}): RunDetail {
  return { ...storedRun(runIds.planned), kind: 'deploy', state: 'planned', change_window: closed, emergency_start: null, ...extra }
}

const requested: EmergencyStartRequest = {
  reason: 'Login is down for customers',
  requested_by_name: 'Yael Cohen',
  requested_at: '2026-12-12T08:00:00Z',
  confirmed_by_name: '',
  confirmed_at: null,
}

// The session loads before anything renders; the negative checks wait for it so they cannot pass early.
const sessionLoaded = () => waitFor(() => expect(screen.queryByText('Loading your session')).not.toBeInTheDocument())

const askPath = `/api/v1/runs/${runIds.planned}/emergency-start`
const confirmPath = `${askPath}/confirm`

describe('EmergencyStart visibility', () => {
  it.each([
    ['a restore run', { kind: 'restore' as const }],
    ['a running run', { state: 'running' as const }],
    ['an ungoverned run', { change_window: { ...closed, governed: false } }],
  ])('is hidden for %s', async (_name, extra) => {
    renderApp(<EmergencyStart run={runWith(extra)} reload={vi.fn()} />, { me: adminMe })
    await sessionLoaded()
    expect(screen.queryByRole('button', { name: 'Emergency start' })).not.toBeInTheDocument()
    expect(screen.queryByText(/emergency start/i)).not.toBeInTheDocument()
  })
})

describe('asking for an emergency start', () => {
  it('posts the reason and reloads the run', async () => {
    const bodies: unknown[] = []
    server.use(
      http.post(askPath, async ({ request }) => {
        bodies.push(await request.json())
        return HttpResponse.json(runWith({ emergency_start: requested }))
      }),
    )
    const reload = vi.fn()
    renderApp(<EmergencyStart run={runWith()} reload={reload} />, { me: adminMe })

    await userEvent.click(await screen.findByRole('button', { name: 'Emergency start' }))
    const reason = screen.getByRole('textbox', { name: 'Reason (who needs this and why)' })
    expect(reason).toHaveAttribute('maxlength', '300')
    await userEvent.type(reason, 'Login is down for customers')
    await userEvent.click(screen.getByRole('button', { name: 'Ask for emergency start' }))

    await waitFor(() => expect(reload).toHaveBeenCalled())
    expect(bodies).toEqual([{ reason: 'Login is down for customers' }])
  })
})

describe('asking while the window is open', () => {
  it('hides the button and sends no request when the run is inside its window', async () => {
    const asks: unknown[] = []
    server.use(http.post(askPath, () => { asks.push(true); return HttpResponse.json(runWith()) }))
    renderApp(<EmergencyStart run={runWith({ change_window: { ...closed, open: true } })} reload={vi.fn()} />, { me: adminMe })
    await sessionLoaded()
    expect(screen.queryByRole('button', { name: 'Emergency start' })).not.toBeInTheDocument()
    expect(asks).toEqual([])
  })
})

describe('a refused ask', () => {
  it('reloads the run and shows the server message on a 409', async () => {
    server.use(
      http.post(askPath, () =>
        HttpResponse.json({ error: { code: 'conflict', message: 'the run changed: it has already started' } }, { status: 409 }),
      ),
    )
    const reload = vi.fn()
    renderApp(<EmergencyStart run={runWith()} reload={reload} />, { me: adminMe })

    await userEvent.click(await screen.findByRole('button', { name: 'Emergency start' }))
    await userEvent.type(screen.getByRole('textbox', { name: 'Reason (who needs this and why)' }), 'hotfix')
    await userEvent.click(screen.getByRole('button', { name: 'Ask for emergency start' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('the run changed: it has already started')
    expect(reload).toHaveBeenCalled()
  })
})

describe('the reason', () => {
  it('is trimmed before it is sent', async () => {
    const bodies: unknown[] = []
    server.use(
      http.post(askPath, async ({ request }) => {
        bodies.push(await request.json())
        return HttpResponse.json(runWith({ emergency_start: requested }))
      }),
    )
    renderApp(<EmergencyStart run={runWith()} reload={vi.fn()} />, { me: adminMe })

    await userEvent.click(await screen.findByRole('button', { name: 'Emergency start' }))
    await userEvent.type(screen.getByRole('textbox', { name: 'Reason (who needs this and why)' }), '  hotfix  ')
    await userEvent.click(screen.getByRole('button', { name: 'Ask for emergency start' }))

    await waitFor(() => expect(bodies).toHaveLength(1))
    expect(bodies).toEqual([{ reason: 'hotfix' }])
  })
})

describe('confirming an emergency start', () => {
  it('shows who asked and why, and posts the confirmation', async () => {
    let confirmed = 0
    server.use(
      http.post(confirmPath, () => {
        confirmed += 1
        return HttpResponse.json(runWith({ emergency_start: { ...requested, confirmed_by_name: 'Dana Levi', confirmed_at: '2026-12-12T08:05:00Z' } }))
      }),
    )
    const reload = vi.fn()
    renderApp(<EmergencyStart run={runWith({ emergency_start: requested })} reload={reload} />, { me: adminMe })

    expect(
      await screen.findByText('Emergency start asked by Yael Cohen: Login is down for customers. A second person must confirm it.'),
    ).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Confirm emergency start' }))

    await waitFor(() => expect(reload).toHaveBeenCalled())
    expect(confirmed).toBe(1)
  })

  it('shows the server message when the confirmation is refused', async () => {
    server.use(
      http.post(confirmPath, () =>
        HttpResponse.json(
          { error: { code: 'forbidden', message: 'an emergency start needs a second person: you asked for it' } },
          { status: 403 },
        ),
      ),
    )
    const reload = vi.fn()
    renderApp(<EmergencyStart run={runWith({ emergency_start: requested })} reload={reload} />, { me: adminMe })

    await userEvent.click(await screen.findByRole('button', { name: 'Confirm emergency start' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('an emergency start needs a second person: you asked for it')
    expect(reload).not.toHaveBeenCalled()
  })

  it('says who confirmed it once it is confirmed', async () => {
    const confirmedRun = runWith({
      emergency_start: { ...requested, confirmed_by_name: 'Dana Levi', confirmed_at: '2026-12-12T08:05:00Z' },
    })
    renderApp(<EmergencyStart run={confirmedRun} reload={vi.fn()} />, { me: adminMe })
    expect(
      await screen.findByText('Emergency start confirmed by Dana Levi (asked by Yael Cohen: Login is down for customers).'),
    ).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Confirm emergency start' })).not.toBeInTheDocument()
  })
})
