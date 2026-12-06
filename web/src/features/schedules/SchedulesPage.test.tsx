import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { adminMe, devSchedulerMe, failNext, mockState, requests, scheduleManagerMe, viewerMe } from '../../test/server'
import { chooseOption } from '../../test/select'

// The fixtures' first schedule is due Fri 27 Nov 19:00Z; only the clock's date is faked, so timers and the network behave.
beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date('2026-11-27T08:00:00Z'))
})
afterEach(() => vi.useRealTimers())

async function open(me = adminMe, route = '/schedules') {
  const view = renderApp(<App />, { route, me })
  await screen.findByRole('table', { name: 'Schedules' })
  return view
}

const rowOf = (name: string) => screen.getByRole('row', { name: new RegExp(name) })

describe('the Schedules list', () => {
  it('summarises the schedules: how many are active, how many are paused and which starts next', async () => {
    await open()
    expect(screen.getByRole('group', { name: 'Active' })).toHaveTextContent('2')
    const paused = screen.getByRole('group', { name: 'Paused' })
    expect(paused).toHaveTextContent('1')
    expect(paused).toHaveTextContent('1 paused by the system')
    const next = screen.getByRole('group', { name: 'Next to start' })
    expect(next).toHaveTextContent('Weekday evening backend')
    expect(next).toHaveTextContent('Fri 27 Nov · 20:00')
    expect(next).toHaveTextContent('in 11h')
  })

  it('says there is nothing to start when no active schedule has a next time', async () => {
    mockState().schedules.forEach((schedule) => {
      if (schedule.state === 'active') schedule.next_fire_at = null
    })
    await open()
    expect(screen.getByRole('group', { name: 'Next to start' })).toHaveTextContent('Nothing scheduled')
  })

  it('shows what each schedule runs, when it repeats, when it is next due, how it last went and who owns it', async () => {
    await open()
    const headers = within(screen.getByRole('table', { name: 'Schedules' }))
      .getAllByRole('columnheader')
      .map((header) => header.textContent)
    expect(headers).toEqual(['Schedule', 'Repeats', 'Next run', 'Last run', 'Owner', 'On'])
    const row = within(rowOf('Weekday evening backend'))
    expect(row.getByRole('link', { name: 'Weekday evening backend' })).toHaveAttribute('href', '/schedules/1')
    expect(row.getByText('Active')).toBeInTheDocument()
    expect(row.getByText('Backend and microservices')).toBeInTheDocument()
    expect(row.getByText('hetzner-01')).toBeInTheDocument()
    expect(row.getByRole('img', { name: 'Monday, Tuesday, Wednesday, Thursday, Friday' })).toBeInTheDocument()
    expect(row.getByText('Mon–Fri at 20:00 · Berlin')).toBeInTheDocument()
    expect(row.getByText('in 11h')).toBeInTheDocument()
    expect(row.getByText('Fri 27 Nov · 20:00')).toBeInTheDocument()
    expect(row.getByRole('link', { name: 'Started #104' })).toHaveAttribute('href', '/runs/104')
    expect(row.getByText('Dana Levi')).toBeInTheDocument()
    expect(row.getByText('DL')).toBeInTheDocument()
  })

  it('lists the days from the instance first day of the week', async () => {
    mockState().general = { ...mockState().general, week_start: 'monday', default_timezone: 'UTC' }
    mockState().schedules[0]!.weekdays = [0, 1, 3]
    await open()
    const row = within(rowOf('Weekday evening backend'))
    expect(await row.findByRole('img', { name: 'Monday, Wednesday, Sunday' })).toBeInTheDocument()
    expect(row.getByText('Mon, Wed, Sun at 20:00 · Berlin')).toBeInTheDocument()
  })

  it('writes a one-off as Once with its date, and a day away as a count of days', async () => {
    await open()
    const row = within(rowOf('Thursday release'))
    expect(row.getByText('Once · Thu 3 Dec')).toBeInTheDocument()
    expect(row.getByText('in 6 days')).toBeInTheDocument()
    expect(row.getByText('Not yet')).toBeInTheDocument()
  })

  it('shows a paused schedule as paused, what to do about it, and its last refusal', async () => {
    await open()
    const row = within(rowOf('Stop dev at night'))
    expect(row.getAllByText('Paused').length).toBeGreaterThan(0)
    expect(row.getByText('Resume to schedule again')).toBeInTheDocument()
    expect(row.getByText('Refused')).toBeInTheDocument()
    expect(row.getByRole('switch', { name: 'Resume Stop dev at night' })).toHaveAttribute('aria-checked', 'false')
  })

  it('shows a finished schedule as done with no switch', async () => {
    mockState().schedules[1]!.state = 'done'
    mockState().schedules[1]!.next_fire_at = null
    await open()
    const row = within(rowOf('Thursday release'))
    expect(row.getByText('No more runs')).toBeInTheDocument()
    expect(row.getAllByText('Finished').length).toBeGreaterThan(0)
    expect(row.queryByRole('switch')).not.toBeInTheDocument()
  })

  it('offers New schedule, and a switch that is on for an active schedule, to a person who may manage it', async () => {
    await open()
    expect(within(rowOf('Weekday evening backend')).getByRole('switch', { name: 'Pause Weekday evening backend' })).toHaveAttribute('aria-checked', 'true')
    expect(screen.getByRole('link', { name: 'New schedule' })).toHaveAttribute('href', '/schedules/new')
    // Edit and Delete live on the schedule's own page now.
    expect(screen.queryByRole('button', { name: /Delete/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /Edit/ })).not.toBeInTheDocument()
  })

  it('shows a switch only on the rows the person may manage, and no New schedule to someone without the grant', async () => {
    await open(devSchedulerMe)
    expect(within(rowOf('Weekday evening backend')).getByRole('switch')).toBeInTheDocument()
    expect(within(rowOf('Thursday release')).queryByRole('switch')).not.toBeInTheDocument() // preprod, not dev
    expect(screen.getByRole('link', { name: 'New schedule' })).toBeInTheDocument()
  })

  it('shows a viewer the schedules and no switches', async () => {
    await open(viewerMe)
    expect(screen.getAllByRole('row').length).toBeGreaterThan(1)
    expect(screen.queryByRole('switch')).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'New schedule' })).not.toBeInTheDocument()
  })

  it('pauses and resumes with the switch, and stays on the list', async () => {
    await open(scheduleManagerMe)
    await userEvent.click(within(rowOf('Weekday evening backend')).getByRole('switch', { name: 'Pause Weekday evening backend' }))
    await within(rowOf('Weekday evening backend')).findByRole('switch', { name: 'Resume Weekday evening backend' })
    expect(mockState().schedules.find((s) => s.id === 1)?.state).toBe('paused')
    expect(screen.getByRole('table', { name: 'Schedules' })).toBeInTheDocument()
    await userEvent.click(within(rowOf('Weekday evening backend')).getByRole('switch', { name: 'Resume Weekday evening backend' }))
    await within(rowOf('Weekday evening backend')).findByRole('switch', { name: 'Pause Weekday evening backend' })
    expect(mockState().schedules.find((s) => s.id === 1)?.state).toBe('active')
  })

  it('tells the person when the switch could not pause the schedule', async () => {
    await open(scheduleManagerMe)
    failNext('POST', '/api/v1/schedules/1/pause', 500, 'internal', 'The database is busy')
    await userEvent.click(within(rowOf('Weekday evening backend')).getByRole('switch', { name: 'Pause Weekday evening backend' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('The database is busy')
  })

  it('opens the schedule when its row is clicked, and also from the name link', async () => {
    const view = await open()
    await userEvent.click(within(rowOf('Thursday release')).getByText('Ron Shapira'))
    expect(await screen.findByRole('heading', { name: /Thursday release/, level: 1 })).toBeInTheDocument()
    expect(view.location().pathname).toBe('/schedules/2')
  })

  it('keeps the name a link for keyboard users', async () => {
    const view = await open()
    const link = within(rowOf('Thursday release')).getByRole('link', { name: 'Thursday release' })
    link.focus()
    await userEvent.keyboard('{Enter}')
    expect(await screen.findByRole('heading', { name: /Thursday release/, level: 1 })).toBeInTheDocument()
    expect(view.location().pathname).toBe('/schedules/2')
  })

  it('searches the name, the job and the environment as you type', async () => {
    await open()
    await userEvent.type(screen.getByRole('searchbox', { name: /Search/ }), 'billing')
    expect(screen.getByRole('link', { name: 'Thursday release' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Weekday evening backend' })).not.toBeInTheDocument()
    await userEvent.clear(screen.getByRole('searchbox', { name: /Search/ }))
    await userEvent.type(screen.getByRole('searchbox', { name: /Search/ }), 'hetzner-02')
    expect(screen.getByRole('link', { name: 'Stop dev at night' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Thursday release' })).not.toBeInTheDocument()
    await userEvent.clear(screen.getByRole('searchbox', { name: /Search/ }))
    await userEvent.type(screen.getByRole('searchbox', { name: /Search/ }), 'evening')
    expect(screen.getByRole('link', { name: 'Weekday evening backend' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Stop dev at night' })).not.toBeInTheDocument()
  })

  it('says no schedules match when the search finds nothing', async () => {
    await open()
    await userEvent.type(screen.getByRole('searchbox', { name: /Search/ }), 'zzz')
    expect(screen.getByText('No schedules match')).toBeInTheDocument()
    expect(screen.queryByRole('table', { name: 'Schedules' })).not.toBeInTheDocument()
  })

  it('says nothing is scheduled when there are no schedules at all', async () => {
    mockState().schedules.length = 0
    renderApp(<App />, { route: '/schedules', me: adminMe })
    expect(await screen.findByText('Nothing is scheduled yet.')).toBeInTheDocument()
    expect(screen.getByRole('group', { name: 'Next to start' })).toHaveTextContent('Nothing scheduled')
  })

  it('counts the schedules in each state, and filters by state through the server', async () => {
    await open()
    const state = screen.getByRole('group', { name: 'State' })
    expect(within(state).getByRole('button', { name: 'All 3' })).toHaveAttribute('aria-pressed', 'true')
    expect(within(state).getByRole('button', { name: 'Active 2' })).toBeInTheDocument()
    expect(within(state).getByRole('button', { name: 'Paused 1' })).toBeInTheDocument()
    expect(within(state).getByRole('button', { name: 'Done 0' })).toBeInTheDocument()
    await userEvent.click(within(state).getByRole('button', { name: 'Paused 1' }))
    await screen.findByRole('link', { name: 'Stop dev at night' })
    expect(screen.queryByRole('link', { name: 'Weekday evening backend' })).not.toBeInTheDocument()
    expect(requests.some((request) => request.path === '/api/v1/schedules' && request.search.includes('state=paused'))).toBe(true)
    // The counts and tiles stay those of the whole list.
    expect(within(state).getByRole('button', { name: 'All 3' })).toBeInTheDocument()
  })

  it('still filters by state from the address', async () => {
    await open(adminMe, '/schedules?state=paused')
    expect(screen.getByRole('button', { name: 'Paused 1' })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.queryByRole('link', { name: 'Weekday evening backend' })).not.toBeInTheDocument()
  })

  it('filters by job, environment and owner too', async () => {
    await open()
    await chooseOption(userEvent, screen.getByLabelText('Environment'), 'preprod-01')
    await screen.findByRole('link', { name: 'Thursday release' })
    expect(screen.queryByRole('link', { name: 'Weekday evening backend' })).not.toBeInTheDocument()
    await chooseOption(userEvent, screen.getByLabelText('Environment'), '')
    await chooseOption(userEvent, screen.getByLabelText('Job'), 'deploy-backend')
    await screen.findByRole('link', { name: 'Weekday evening backend' })
    expect(screen.queryByRole('link', { name: 'Thursday release' })).not.toBeInTheDocument()
    await chooseOption(userEvent, screen.getByLabelText('Job'), '')
    await chooseOption(userEvent, screen.getByLabelText('Owner'), '7')
    await screen.findByRole('link', { name: 'Thursday release' })
    expect(screen.queryByRole('link', { name: 'Stop dev at night' })).not.toBeInTheDocument()
  })
})
