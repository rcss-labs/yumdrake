import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { adminMe, mockState, scheduleManagerMe, viewerMe } from '../../test/server'

// Fri 27 Nov 2026 09:00 in Berlin. Only the clock's date is faked, so timers and the network behave.
beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date('2026-11-27T08:00:00Z'))
})
afterEach(() => vi.useRealTimers())

async function open(id: number, me = adminMe) {
  const view = renderApp(<App />, { route: `/schedules/${id}`, me })
  await screen.findByRole('heading', { level: 1 })
  return view
}

describe('a schedule page', () => {
  it('names the schedule, its state, and says in a sentence what runs where and when', async () => {
    await open(1)
    expect(await screen.findByRole('heading', { name: /Weekday evening backend/, level: 1 })).toHaveTextContent('Active')
    expect(screen.getByText('Backend and microservices in hetzner-01, Mon–Fri at 20:00 (Europe/Berlin)')).toBeInTheDocument()
    const crumbs = within(screen.getByRole('navigation', { name: 'Breadcrumb' }))
    expect(crumbs.getByRole('link', { name: 'Schedules' })).toHaveAttribute('href', '/schedules')
    expect(crumbs.getByText('Weekday evening backend')).toBeInTheDocument()
  })

  it('shows what it runs: the job, the environment and each group with its version and services', async () => {
    await open(1)
    const card = within(screen.getByRole('region', { name: 'What it runs' }))
    expect(card.getByRole('link', { name: 'Backend and microservices' })).toHaveAttribute('href', '/jobs/deploy-backend')
    expect(card.getByText('hetzner-01')).toBeInTheDocument()
    expect(card.getByText('backends')).toBeInTheDocument()
    expect(card.getByText('1.9.4')).toBeInTheDocument()
    expect(card.getByText('backend-api')).toBeInTheDocument()
  })

  it('shows a service pinned to its own version with that version', async () => {
    mockState().schedules[0]!.selection = { backends: { version: '1.9.4', services: { 'backend-api': '1.9.2' } } }
    await open(1)
    expect(screen.getByText('backend-api@1.9.2')).toBeInTheDocument()
  })

  it('shows when it runs and the next three times, on the schedule\'s own clock, and who it runs as', async () => {
    await open(1)
    const card = within(screen.getByRole('region', { name: 'When' }))
    expect(card.getByText('Mon–Fri at 20:00')).toBeInTheDocument()
    expect(card.getByText('Europe/Berlin')).toBeInTheDocument()
    expect(card.getByRole('img', { name: 'Monday, Tuesday, Wednesday, Thursday, Friday' })).toBeInTheDocument()
    const coming = within(card.getByRole('list', { name: 'Coming up' })).getAllByRole('listitem')
    expect(coming.map((item) => item.textContent)).toEqual([
      'Fri 27 Nov · 20:00in 11h',
      'Mon 30 Nov · 20:00in 3 days',
      'Tue 1 Dec · 20:00in 4 days',
    ])
    expect(card.getByText('Runs as Dana Levi')).toBeInTheDocument()
  })

  it('shows the single time of a one-off, and says when it has not come due yet', async () => {
    await open(2)
    const card = within(screen.getByRole('region', { name: 'When' }))
    expect(card.getByText('Once, Thu 3 Dec at 22:00')).toBeInTheDocument()
    expect(within(card.getByRole('list', { name: 'Coming up' })).getByText('Thu 3 Dec · 22:00')).toBeInTheDocument()
    expect(screen.getByText("Hasn't come due yet. Each time it does, you'll see what happened here.")).toBeInTheDocument()
  })

  it('lists the history with time, outcome, reason and a link to the run', async () => {
    await open(1)
    const history = within(screen.getByRole('list', { name: 'History' }))
    const rows = history.getAllByRole('listitem')
    expect(rows).toHaveLength(2)
    expect(within(rows[0]!).getByText('Started')).toBeInTheDocument()
    expect(within(rows[0]!).getByText('Thu 26 Nov · 20:00')).toBeInTheDocument()
    expect(within(rows[0]!).getByRole('link', { name: 'Run #104' })).toHaveAttribute('href', '/runs/104')
    expect(within(rows[1]!).getByText('Skipped')).toBeInTheDocument()
    expect(within(rows[1]!).getByText('previous run still open')).toBeInTheDocument()
  })

  it('shows why a paused schedule is paused, and that it has nothing coming up', async () => {
    await open(3)
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('Paused')
    const banner = screen.getByRole('status')
    expect(banner).toHaveTextContent('Paused')
    expect(banner).toHaveTextContent('owner disabled')
    expect(screen.getByText('Nothing while paused.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Resume' })).toBeInTheDocument()
  })

  it('says it was paused by the person when no reason was recorded', async () => {
    mockState().schedules[2]!.pause_reason = ''
    await open(3)
    expect(screen.getByRole('status')).toHaveTextContent('Paused by you. It starts no runs until you resume it.')
  })

  it('says a finished schedule has finished, and offers no pause', async () => {
    mockState().schedules[1]!.state = 'done'
    mockState().schedules[1]!.next_fire_at = null
    await open(2)
    expect(screen.getByText('It has finished.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Pause|Resume/ })).not.toBeInTheDocument()
  })

  it('pauses and resumes from the page', async () => {
    await open(1, scheduleManagerMe)
    await userEvent.click(screen.getByRole('button', { name: 'Pause' }))
    expect(await screen.findByRole('button', { name: 'Resume' })).toBeInTheDocument()
    expect(mockState().schedules.find((s) => s.id === 1)?.state).toBe('paused')
    expect(screen.getByRole('status')).toHaveTextContent('Paused by you')
    await userEvent.click(screen.getByRole('button', { name: 'Resume' }))
    expect(await screen.findByRole('button', { name: 'Pause' })).toBeInTheDocument()
    expect(mockState().schedules.find((s) => s.id === 1)?.state).toBe('active')
  })

  it('deletes after a confirmation and goes back to the list', async () => {
    const view = await open(1, scheduleManagerMe)
    await userEvent.click(screen.getByRole('button', { name: 'Delete' }))
    const dialog = await screen.findByRole('dialog', { name: 'Delete Weekday evening backend?' })
    expect(dialog).toHaveTextContent("It won't start any more runs. Runs it already started stay in Runs.")
    await userEvent.click(within(dialog).getByRole('button', { name: 'Delete schedule' }))
    await screen.findByRole('heading', { name: 'Schedules', level: 1 })
    expect(view.location().pathname).toBe('/schedules')
    expect(mockState().schedules.some((s) => s.id === 1)).toBe(false)
  })

  it('does not delete when the confirmation is declined', async () => {
    await open(1, scheduleManagerMe)
    await userEvent.click(screen.getByRole('button', { name: 'Delete' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Go back' }))
    expect(mockState().schedules.some((s) => s.id === 1)).toBe(true)
  })

  it('offers Edit, Pause and Delete only to a person who may manage it', async () => {
    await open(1, adminMe)
    expect(screen.getByRole('link', { name: 'Edit' })).toHaveAttribute('href', '/schedules/1/edit')
    expect(screen.getByRole('button', { name: 'Delete' })).toBeInTheDocument()
  })

  it('shows a viewer the schedule without any action', async () => {
    await open(1, viewerMe)
    expect(screen.queryByRole('link', { name: 'Edit' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Pause|Resume|Delete/ })).not.toBeInTheDocument()
  })

  it('says so for a schedule that does not exist', async () => {
    renderApp(<App />, { route: '/schedules/99', me: adminMe })
    expect(await screen.findByText('Schedule not found')).toBeInTheDocument()
  })
})
