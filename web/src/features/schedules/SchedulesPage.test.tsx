import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { adminMe, devSchedulerMe, failNext, mockState, scheduleManagerMe, viewerMe } from '../../test/server'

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
    expect(screen.getByRole('group', { name: 'Filter and sort' })).toBeInTheDocument()
    expect(screen.queryByRole('table', { name: 'Schedules' })).not.toBeInTheDocument()
  })

  it('says nothing is scheduled when there are no schedules at all', async () => {
    mockState().schedules.length = 0
    renderApp(<App />, { route: '/schedules', me: adminMe })
    expect(await screen.findByText('Nothing is scheduled yet.')).toBeInTheDocument()
    expect(screen.getByRole('group', { name: 'Next to start' })).toHaveTextContent('Nothing scheduled')
  })

  const bar = () => within(screen.getByRole('group', { name: 'Filter and sort' }))
  const names = () => screen.getAllByRole('row').slice(1).map((row) => within(row).getAllByRole('link')[0]?.textContent)

  it('filters by state, job, environment and owner from the bar, with counts, and keeps the tiles as they are', async () => {
    await open()
    expect(screen.getByRole('status')).toHaveTextContent('3 schedules')
    await userEvent.click(bar().getByRole('button', { name: 'State' }))
    const menu = screen.getByRole('dialog', { name: 'State' })
    expect(within(menu).getByRole('checkbox', { name: 'Active 2' })).toBeInTheDocument()
    await userEvent.click(within(menu).getByRole('checkbox', { name: 'Paused 1' }))
    await userEvent.keyboard('{Escape}')
    expect(names()).toEqual(['Stop dev at night'])
    expect(screen.getByRole('status')).toHaveTextContent('1 of 3 schedules')
    expect(screen.getByRole('group', { name: 'Active' })).toHaveTextContent('2')
    await userEvent.click(screen.getByRole('button', { name: 'Reset' }))
    await userEvent.click(bar().getByRole('button', { name: 'Environment' }))
    await userEvent.click(within(screen.getByRole('dialog', { name: 'Environment' })).getByRole('checkbox', { name: /preprod-01/ }))
    await userEvent.keyboard('{Escape}')
    expect(names()).toEqual(['Thursday release'])
    await userEvent.click(screen.getByRole('button', { name: 'Reset' }))
    await userEvent.click(bar().getByRole('button', { name: 'Owner' }))
    await userEvent.click(within(screen.getByRole('dialog', { name: 'Owner' })).getByRole('checkbox', { name: /Ron Shapira/ }))
    await userEvent.keyboard('{Escape}')
    expect(names()).toEqual(['Thursday release'])
  })

  it('still filters from the old address parameters', async () => {
    await open(adminMe, '/schedules?state=paused')
    expect(names()).toEqual(['Stop dev at night'])
    expect(bar().getByRole('button', { name: 'State Paused' })).toBeInTheDocument()
  })

  it('still filters by job, environment and owner from the old address parameters', async () => {
    await open(adminMe, '/schedules?job=deploy-backend&owner=1')
    expect(names()).toEqual(['Weekday evening backend'])
  })

  it('lists the schedules in the order they were made until a header is clicked', async () => {
    mockState().schedules.sort((a, b) => a.id - b.id)
    const made = mockState().schedules.map((schedule) => schedule.name)
    await open()
    expect(names()).toEqual(made)
    await userEvent.click(screen.getByRole('button', { name: 'Schedule' }))
    expect(names()).toEqual(['Stop dev at night', 'Thursday release', 'Weekday evening backend'])
    expect(screen.getByRole('columnheader', { name: 'Schedule' })).toHaveAttribute('aria-sort', 'ascending')
  })

  it('sorts by the name from the Sort menu', async () => {
    await open()
    await userEvent.click(screen.getByRole('button', { name: /^Sort:/ }))
    await userEvent.click(screen.getByRole('radio', { name: 'Schedule' }))
    await userEvent.keyboard('{Escape}')
    expect(names()).toEqual(['Stop dev at night', 'Thursday release', 'Weekday evening backend'])
  })
})
