import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { failNext, mockState, requests } from '../../test/server'
import { signInAs } from '../../test/handlers'

// The fixtures sit around Fri 27 Nov 2026 08:00Z; only the clock's date is faked, so timers and the network behave.
beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date('2026-11-27T08:00:00Z'))
})
afterEach(() => vi.useRealTimers())

async function open(route = '/calendar') {
  const view = renderApp(<App />, { route })
  await screen.findByRole('table', { name: 'Calendar' })
  return view
}

const bar = () => within(screen.getByRole('group', { name: 'Filter and sort' }))
async function choose(field: string, choice: string | RegExp) {
  await userEvent.click(bar().getByRole('button', { name: new RegExp(`^${field}`) }))
  await userEvent.click(within(screen.getByRole('dialog', { name: field })).getByRole('checkbox', { name: choice }))
  await userEvent.keyboard('{Escape}')
}
const calendarRequests = () => requests.filter((seen) => seen.path === '/api/v1/calendar')

describe('the Calendar page', () => {
  it('shows the month with its freeze band, a run and a scheduled occurrence, each linked to its page', async () => {
    await open()
    expect(screen.getByRole('heading', { name: 'Calendar', level: 1 })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'November 2026', level: 2 })).toBeInTheDocument()
    expect(screen.getAllByRole('link', { name: 'Freeze: Quarter-end change freeze, prod-01' })[0]).toHaveAttribute('href', '/freezes')
    expect(screen.getByRole('link', { name: /^Run #104 / })).toHaveAttribute('href', '/runs/104')
    expect(screen.getAllByRole('link', { name: /^Weekday evening backend scheduled in hetzner-01/ })[0]).toHaveAttribute(
      'href',
      '/schedules/1',
    )
  })

  it('asks the server for the six Sunday-first weeks the month shows by default, in local time', async () => {
    await open()
    const request = requests.find((seen) => seen.path === '/api/v1/calendar')
    const params = new URLSearchParams(request?.search.slice(1))
    expect(params.get('from')).toBe(new Date(2026, 10, 1).toISOString())
    expect(params.get('to')).toBe(new Date(2026, 11, 13).toISOString())
  })

  it('heads the grid Sunday first and titles the week Sunday to Saturday when the week starts on Sunday', async () => {
    await open('/calendar?view=week')
    expect(await screen.findByRole('heading', { name: '22 Nov – 28 Nov 2026', level: 2 })).toBeInTheDocument()
    expect(screen.getAllByRole('columnheader').map((header) => header.textContent)).toEqual(['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'])
  })

  it('asks the server for the six Monday-first weeks and heads the grid Monday first when the week starts on Monday', async () => {
    mockState().general = { ...mockState().general, week_start: 'monday' }
    await open()
    await waitFor(() => expect(screen.getAllByRole('columnheader')[0]).toHaveTextContent('Mon'))
    expect(screen.getAllByRole('columnheader').map((header) => header.textContent)).toEqual(['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'])
    await waitFor(() => {
      const request = requests.filter((seen) => seen.path === '/api/v1/calendar').at(-1)
      const params = new URLSearchParams(request?.search.slice(1))
      expect(params.get('from')).toBe(new Date(2026, 9, 26).toISOString())
      expect(params.get('to')).toBe(new Date(2026, 11, 7).toISOString())
    })
  })

  it('moves a month forward with Next, keeps the month in the URL, and returns with Today', async () => {
    const view = await open()
    await userEvent.click(screen.getByRole('button', { name: 'Next month' }))
    expect(await screen.findByRole('heading', { name: 'December 2026', level: 2 })).toBeInTheDocument()
    expect(view.location().search).toContain('date=2026-12-01')
    await userEvent.click(screen.getByRole('button', { name: 'Today' }))
    expect(await screen.findByRole('heading', { name: 'November 2026', level: 2 })).toBeInTheDocument()
    expect(view.location().search).not.toContain('date=')
  })

  it('shows one week, titled with its dates, when Week is chosen', async () => {
    mockState().general = { ...mockState().general, week_start: 'monday' }
    const view = await open()
    await userEvent.click(within(screen.getByRole('group', { name: 'View' })).getByRole('button', { name: 'Week' }))
    expect(await screen.findByRole('heading', { name: '23 Nov – 29 Nov 2026', level: 2 })).toBeInTheDocument()
    expect(view.location().search).toContain('view=week')
  })

  it('keeps only the items of the chosen environment', async () => {
    const view = await open()
    await choose('Environment', 'prod-01')
    expect(view.location().search).toContain('environment=prod-01')
    await waitFor(() => expect(screen.queryByRole('link', { name: /^Run #104 / })).not.toBeInTheDocument())
    expect(screen.getAllByRole('link', { name: 'Freeze: Quarter-end change freeze, prod-01' })[0]).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /^Run #105 / })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /^Freeze: Database migration/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /Weekday evening backend/ })).not.toBeInTheDocument()
  })

  it('keeps only the items of the chosen label', async () => {
    await open()
    await choose('Label', 'dev')
    await waitFor(() => expect(screen.queryByRole('link', { name: /^Run #105 / })).not.toBeInTheDocument())
    expect(screen.getByRole('link', { name: /^Run #104 / })).toBeInTheDocument()
    expect(screen.getAllByRole('link', { name: /^Weekday evening backend scheduled/ })[0]).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /^Freeze: Quarter-end/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /Thursday release/ })).not.toBeInTheDocument()
  })

  it('has no Sort menu, since the dates give the order', async () => {
    await open()
    expect(bar().queryByRole('button', { name: /^Sort/ })).not.toBeInTheDocument()
  })

  it('filters the loaded entries by type and by job', async () => {
    await open()
    await choose('Type', /^Run/)
    expect(screen.getByRole('link', { name: /^Run #104 / })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /scheduled in/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /^Freeze:/ })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Reset' }))
    await choose('Job', /deploy-backend|Backend/)
    expect(screen.queryByRole('link', { name: /^Run #105 / })).not.toBeInTheDocument()
    expect(screen.getAllByRole('link', { name: /^Weekday evening backend scheduled/ })[0]).toBeInTheDocument()
  })

  it('keeps a freeze on every job and the change windows when a job is chosen, since they apply to it', async () => {
    mockState().calendar.change_windows = [
      {
        window_id: 9,
        name: 'Patch window',
        environment: 'prod-01',
        label: 'prod',
        description: 'Patching',
        starts_at: new Date(2026, 10, 24, 9).toISOString(),
        ends_at: new Date(2026, 10, 24, 16).toISOString(),
      },
    ]
    await open()
    expect(screen.getAllByRole('link', { name: /^Freeze: Quarter-end/ })[0]).toBeInTheDocument()
    expect(screen.getAllByText(/Patch window/)[0]).toBeInTheDocument()
    await choose('Job', /deploy-backend|Backend/)
    expect(screen.queryByRole('link', { name: /^Run #105 / })).not.toBeInTheDocument()
    expect(screen.getAllByRole('link', { name: /^Freeze: Quarter-end/ })[0]).toBeInTheDocument()
    expect(screen.getAllByText(/Patch window/)[0]).toBeInTheDocument()
    // Nothing is left to choose for "no job": every entry without one applies to the chosen job.
    await userEvent.click(bar().getByRole('button', { name: /^Job/ }))
    expect(within(screen.getByRole('dialog', { name: 'Job' })).queryByRole('checkbox', { name: /No specific job/ })).not.toBeInTheDocument()
  })

  it('shows several environments at once, asks the server for none of them, and says the subscribe link cannot follow them', async () => {
    await open()
    await choose('Environment', 'prod-01')
    await choose('Environment', 'hetzner-01')
    await waitFor(() => expect(calendarRequests().at(-1)?.search).not.toContain('environment='))
    expect(screen.getByRole('link', { name: /^Run #104 / })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /^Run #105 / })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /Thursday release/ })).not.toBeInTheDocument()
    expect(screen.getByText(/A link follows one environment and one label.*2 environments/)).toBeInTheDocument()
    await userEvent.click(await screen.findByRole('button', { name: 'Make a link' }))
    expect(await screen.findByText('This link shows every environment.')).toBeInTheDocument()
  })

  it('asks the server for the one environment when a single one is chosen, and the link carries it', async () => {
    await open()
    await choose('Environment', 'prod-01')
    await waitFor(() => expect(calendarRequests().at(-1)?.search).toContain('environment=prod-01'))
    expect(screen.queryByText(/A link follows one environment/)).not.toBeInTheDocument()
  })

  it('trusts the server for a single choice, also when the inventory cannot be read', async () => {
    failNext('GET', '/api/v1/inventory', 403, 'forbidden', 'No access')
    mockState().calendar.change_windows = [
      {
        window_id: 9,
        name: 'Label window',
        environment: '',
        label: 'prod',
        description: '',
        starts_at: new Date(2026, 10, 24, 9).toISOString(),
        ends_at: new Date(2026, 10, 24, 16).toISOString(),
      },
    ]
    await open('/calendar?environment=prod-01')
    expect(screen.getAllByText(/Label window/)[0]).toBeInTheDocument()
  })

  it('keeps entries whose environment or label it cannot tell when several are chosen and the inventory cannot be read', async () => {
    failNext('GET', '/api/v1/inventory', 403, 'forbidden', 'No access')
    const span = { starts_at: new Date(2026, 10, 24, 9).toISOString(), ends_at: new Date(2026, 10, 24, 16).toISOString(), description: '' }
    mockState().calendar.change_windows = [
      { window_id: 9, name: 'Label window', environment: '', label: 'prod', ...span },
      { window_id: 10, name: 'Environment window', environment: 'prod-01', label: '', ...span },
    ]
    await open('/calendar?environment=prod-01&environment=hetzner-01&label=prod&label=dev')
    expect(screen.getAllByText(/Label window/)[0]).toBeInTheDocument()
    expect(screen.getAllByText(/Environment window/)[0]).toBeInTheDocument()
  })

  it('says so when the filters leave nothing in the range', async () => {
    await open()
    await userEvent.type(screen.getByRole('searchbox', { name: 'Search the calendar' }), 'zzzz')
    expect(screen.getByText('Nothing in this range matches the filters.')).toBeInTheDocument()
  })

  it('shows the error state when the calendar cannot load', async () => {
    failNext('GET', '/api/v1/calendar', 500, 'internal', 'The database is busy')
    renderApp(<App />, { route: '/calendar' })
    expect(await screen.findByRole('alert')).toHaveTextContent('The database is busy')
  })

  it('says when only part of the range is shown', async () => {
    mockState().calendar.runs_truncated = true
    await open()
    expect(screen.getByText(/Only part of this range is shown/)).toBeInTheDocument()
  })

  it('explains the change window colour in the legend', async () => {
    await open()
    expect(screen.getByText('Change window')).toBeInTheDocument()
  })

  it('links a change window to its page for an admin only', async () => {
    const session = mockState().session
    if (!session) throw new Error('the fixture has no signed-in person')
    mockState().calendar.change_windows = [
      {
        window_id: 9,
        name: 'Patch window',
        environment: 'prod-01',
        label: '',
        description: 'Tue 09:00-16:00 Europe/Berlin',
        starts_at: new Date(2026, 10, 24, 9).toISOString(),
        ends_at: new Date(2026, 10, 24, 16).toISOString(),
      },
    ]
    const name = 'Change window: Patch window, prod-01, Tue 24 Nov 09:00-16:00'
    const first = await open()
    expect(screen.getByRole('link', { name })).toHaveAttribute('href', '/admin/change-windows')
    first.unmount()

    signInAs({ ...session, admin: false })
    await open()
    expect(screen.queryByRole('link', { name })).not.toBeInTheDocument()
    expect(screen.getByRole('note', { name })).toBeInTheDocument()
  })

  it('says when the change windows are truncated', async () => {
    mockState().calendar.change_windows_truncated = true
    await open()
    expect(screen.getByText('Only the first 1000 change window spans are shown.')).toBeInTheDocument()
  })

  it('shows the Subscribe panel under the calendar', async () => {
    await open()
    expect(screen.getByRole('heading', { name: 'Subscribe', level: 2 })).toBeInTheDocument()
  })

  it("the +N more link opens that day's week and keeps the filters", async () => {
    const occurrences = mockState().calendar.occurrences
    const template = occurrences[0]
    if (!template) throw new Error('the fixture has no occurrence to copy')
    // Four entries on Mon 23 Nov: the month cell shows three and links to the one more.
    for (const [index, hour] of [8, 9, 10, 11].entries()) {
      occurrences.push({ ...template, schedule_id: 100 + index, at: new Date(2026, 10, 23, hour).toISOString() })
    }
    const view = await open('/calendar?environment=hetzner-01')
    const dayCell = screen.getByRole('cell', { name: 'Mon 23 Nov' })
    await userEvent.click(within(dayCell).getByRole('link', { name: '1 more on Mon 23 Nov' }))
    const params = new URLSearchParams(view.location().search)
    expect(params.get('view')).toBe('week')
    expect(params.get('date')).toBe('2026-11-23')
    expect(params.get('environment')).toBe('hetzner-01')
  })
})
