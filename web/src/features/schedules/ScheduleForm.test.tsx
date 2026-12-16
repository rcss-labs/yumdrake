import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { adminMe, mockState, qaMe, requests, scheduleManagerMe, server } from '../../test/server'
import { chooseOption, optionLabels, optionNamed, selectedValue } from '../../test/select'

const saved = () => requests.filter((request) => request.path === '/api/v1/schedules' && request.method === 'POST')

async function openNew(me = adminMe) {
  const view = renderApp(<App />, { route: '/schedules/new', me })
  await screen.findByRole('button', { name: 'Create schedule' })
  return view
}

async function chooseJob(job = 'deploy-backend') {
  await waitFor(async () => expect(await optionLabels(userEvent, screen.getByLabelText('Job'))).toContain('Backend and microservices'))
  await chooseOption(userEvent, screen.getByLabelText('Job'), job)
  await screen.findAllByText(/Backend services|Portal services|billing/)
  // No version is chosen for the person: a schedule of this job needs one picked.
  if (job === 'deploy-backend') await chooseOption(userEvent, await screen.findByRole('combobox', { name: 'Backend services version' }), '1.9.4')
}

describe('the schedule form', () => {
  it('defaults the time zone to the instance default, and posts a weekly schedule in the API shape the Run form uses', async () => {
    await openNew()
    await chooseJob()
    await userEvent.type(screen.getByLabelText('Name'), 'Nightly backend')
    await userEvent.click(screen.getByRole('button', { name: 'Every week' }))
    await userEvent.click(screen.getByRole('button', { name: 'Clear' }))
    await userEvent.click(screen.getByRole('button', { name: 'Monday' }))
    await userEvent.click(screen.getByRole('button', { name: 'Wednesday' }))
    await userEvent.clear(screen.getByLabelText('Time'))
    await userEvent.type(screen.getByLabelText('Time'), '20:30')
    expect(selectedValue(screen.getByLabelText('Time zone'))).toBe('UTC')
    await userEvent.click(screen.getByRole('button', { name: 'Create schedule' }))
    await waitFor(() => expect(saved()).toHaveLength(1))
    expect(saved()[0]!.body).toEqual({
      name: 'Nightly backend',
      job: 'deploy-backend',
      environment: 'hetzner-01',
      selection: { backends: { version: '1.9.4', services: { 'backend-api': '1.9.4' } } },
      kind: 'weekly',
      weekdays: [1, 3],
      time: '20:30',
      timezone: 'UTC',
    })
  })

  it('sends a one-off as an instant', async () => {
    await openNew()
    await chooseJob()
    await userEvent.type(screen.getByLabelText('Name'), 'Once')
    await userEvent.click(screen.getByRole('button', { name: 'Once' }))
    await userEvent.type(screen.getByLabelText('Date'), '2026-12-03')
    await userEvent.clear(screen.getByLabelText('Time'))
    await userEvent.type(screen.getByLabelText('Time'), '22:00')
    await chooseOption(userEvent, screen.getByLabelText('Time zone'), 'UTC')
    await userEvent.click(screen.getByRole('button', { name: 'Create schedule' }))
    await waitFor(() => expect(saved()).toHaveLength(1))
    expect(saved()[0]!.body).toMatchObject({ kind: 'once', once_at: '2026-12-03T22:00:00.000Z', timezone: 'UTC' })
  })

  it('shows an environment where the job needs approval disabled, with the reason', async () => {
    await openNew()
    await chooseJob()
    const option = await optionNamed(userEvent, await screen.findByLabelText('Environment'), /^prod-01 /)
    expect(option.disabled).toBe(true)
    expect(option.text).toContain('Needs approval, so it cannot be scheduled')
  })

  it('shows the reason of a 422 and keeps the form', async () => {
    await openNew()
    await chooseJob()
    await userEvent.type(screen.getByLabelText('Name'), 'Past')
    await userEvent.click(screen.getByRole('button', { name: 'Once' }))
    await userEvent.type(screen.getByLabelText('Date'), '2020-01-01')
    await userEvent.click(screen.getByRole('button', { name: 'Create schedule' }))
    expect(await screen.findByText('the time must be in the future')).toBeInTheDocument()
    expect(screen.getByLabelText('Name')).toHaveValue('Past')
  })

  it('on edit, says the editor becomes the owner, loads the schedule, and saves with PUT', async () => {
    renderApp(<App />, { route: '/schedules/1/edit', me: scheduleManagerMe })
    await screen.findByRole('button', { name: 'Save changes' })
    expect(screen.getByText('Saving makes you the owner of this schedule.')).toBeInTheDocument()
    expect(screen.getByLabelText('Name')).toHaveValue('Weekday evening backend')
    expect(screen.getByLabelText('Time')).toHaveValue('20:00')
    expect(screen.getByLabelText('Job')).toBeDisabled()
    await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    await waitFor(() => expect(mockState().schedules.find((s) => s.id === 1)?.owner_name).toBe('Maya Segal'))
  })

  it('shows the stored env config branch of a schedule even when no branch list is available', async () => {
    server.use(http.get('/api/v1/jobs/:id/config-branches', () => HttpResponse.json({ groups: [] })))
    const schedule = mockState().schedules.find((s) => s.id === 1)!
    schedule.selection = { backends: { ...schedule.selection.backends!, config_branch: 'release/2.1' } }
    renderApp(<App />, { route: '/schedules/1/edit', me: scheduleManagerMe })
    expect(await screen.findByRole('combobox', { name: 'Backend services env config branch' })).toHaveValue('release/2.1')
  })

  it('opens from the Run tab with the job, environment and choices already filled in', async () => {
    renderApp(<App />, { route: '/jobs/deploy-backend?tab=run&env=hetzner-02', me: adminMe })
    await chooseOption(userEvent, await screen.findByRole('combobox', { name: 'Backend services version' }), '1.9.4')
    await userEvent.click(await screen.findByRole('button', { name: 'Schedule…' }))
    await screen.findByRole('button', { name: 'Create schedule' })
    expect(selectedValue(screen.getByLabelText('Job'))).toBe('deploy-backend')
    expect(selectedValue(screen.getByLabelText('Environment'))).toBe('hetzner-02')
  })

  it('carries the env config branch from the Run tab into the saved schedule', async () => {
    renderApp(<App />, { route: '/jobs/deploy-backend?tab=run', me: adminMe })
    await chooseOption(userEvent, await screen.findByRole('combobox', { name: 'Backend services version' }), '1.9.4')
    await userEvent.type(await screen.findByRole('combobox', { name: 'Backend services env config branch' }), 'release/2.1')
    await userEvent.click(await screen.findByRole('button', { name: 'Schedule…' }))
    await screen.findByRole('button', { name: 'Create schedule' })
    expect(await screen.findByRole('combobox', { name: 'Backend services env config branch' })).toHaveValue('release/2.1')
    await userEvent.type(screen.getByLabelText('Name'), 'With a branch')
    await userEvent.click(screen.getByRole('button', { name: 'Every week' }))
    await userEvent.click(screen.getByRole('button', { name: 'Monday' }))
    await userEvent.click(screen.getByRole('button', { name: 'Create schedule' }))
    await waitFor(() => expect(saved()).toHaveLength(1))
    expect(saved()[0]!.body).toMatchObject({
      selection: { backends: { version: '1.9.4', config_branch: 'release/2.1', services: { 'backend-api': '1.9.4' } } },
    })
  })

  it('hides Schedule… on the Run tab from a person who may run but not schedule', async () => {
    renderApp(<App />, { route: '/jobs/deploy-backend?tab=run', me: qaMe })
    await screen.findByRole('button', { name: 'Run' })
    expect(screen.queryByRole('button', { name: 'Schedule…' })).not.toBeInTheDocument()
  })

  it('has a breadcrumb back to Schedules and names the page', async () => {
    await openNew()
    const crumbs = within(screen.getByRole('navigation', { name: 'Breadcrumb' }))
    expect(crumbs.getByRole('link', { name: 'Schedules' })).toHaveAttribute('href', '/schedules')
    expect(screen.getByRole('heading', { name: 'New schedule', level: 1 })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Cancel' })).toHaveAttribute('href', '/schedules')
  })

  it('picks weekdays with toggle buttons, Sunday first, and sets them with the presets', async () => {
    await openNew()
    const days = within(screen.getByRole('group', { name: 'Days' }))
    expect(days.getAllByRole('button').map((button) => button.getAttribute('aria-label'))).toEqual([
      'Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday',
    ])
    const pressed = () => days.getAllByRole('button').filter((button) => button.getAttribute('aria-pressed') === 'true').map((button) => button.getAttribute('aria-label'))
    expect(pressed()).toEqual(['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday'])
    await userEvent.click(screen.getByRole('button', { name: 'Clear' }))
    expect(pressed()).toEqual([])
    await userEvent.click(days.getByRole('button', { name: 'Tuesday' }))
    expect(pressed()).toEqual(['Tuesday'])
    await userEvent.click(days.getByRole('button', { name: 'Tuesday' }))
    expect(pressed()).toEqual([])
    await userEvent.click(screen.getByRole('button', { name: 'Sun–Thu' }))
    expect(pressed()).toEqual(['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday'])
    await userEvent.click(screen.getByRole('button', { name: 'Every day' }))
    expect(pressed()).toHaveLength(7)
    await userEvent.click(screen.getByRole('button', { name: 'Clear' }))
    expect(pressed()).toEqual([])
  })

  it('follows the instance setting: Monday first with a Mon–Fri preset, Sunday first with a Sun–Thu preset', async () => {
    mockState().general = { ...mockState().general, week_start: 'monday', default_timezone: 'UTC' }
    await openNew()
    const days = within(screen.getByRole('group', { name: 'Days' }))
    await waitFor(() =>
      expect(days.getAllByRole('button').map((button) => button.getAttribute('aria-label'))).toEqual([
        'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday', 'Sunday',
      ]),
    )
    expect(screen.queryByRole('button', { name: 'Sun–Thu' })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Mon–Fri' }))
    const pressed = days.getAllByRole('button').filter((button) => button.getAttribute('aria-pressed') === 'true').map((button) => button.getAttribute('aria-label'))
    expect(pressed).toEqual(['Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday'])
    expect(screen.getByRole('button', { name: 'Every day' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Clear' })).toBeInTheDocument()
  })

  it('pre-selects the work week that matches the first day of the week on a new schedule, and keeps saved days on an edit', async () => {
    const pressed = () =>
      within(screen.getByRole('group', { name: 'Days' })).getAllByRole('button').filter((button) => button.getAttribute('aria-pressed') === 'true').map((button) => button.getAttribute('aria-label'))
    const sundayView = await openNew()
    expect(pressed()).toEqual(['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday'])
    sundayView.unmount()

    mockState().general = { ...mockState().general, week_start: 'monday', default_timezone: 'UTC' }
    const mondayView = await openNew()
    await waitFor(() => expect(pressed()).toEqual(['Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday']))
    mondayView.unmount()

    mockState().schedules[0]!.weekdays = [0, 6]
    renderApp(<App />, { route: '/schedules/1/edit', me: scheduleManagerMe })
    await screen.findByRole('button', { name: 'Save changes' })
    await waitFor(() => expect(requests.some((request) => request.path === '/api/v1/settings/general')).toBe(true))
    expect(pressed()).toEqual(['Saturday', 'Sunday'])
  })

  it('starts a new schedule in the instance default zone, but leaves an edited one in its own', async () => {
    mockState().general = { ...mockState().general, week_start: 'sunday', default_timezone: 'Asia/Jerusalem' }
    const fresh = await openNew()
    await waitFor(() => expect(selectedValue(screen.getByLabelText('Time zone'))).toBe('Asia/Jerusalem'))
    fresh.unmount()
    renderApp(<App />, { route: '/schedules/1/edit', me: scheduleManagerMe })
    await screen.findByRole('button', { name: 'Save changes' })
    await waitFor(() => expect(requests.some((request) => request.path === '/api/v1/settings/general')).toBe(true))
    expect(selectedValue(screen.getByLabelText('Time zone'))).toBe('Europe/Berlin')
  })

  it('asks for at least one day while none is picked, and only for a weekly schedule', async () => {
    await openNew()
    await userEvent.click(screen.getByRole('button', { name: 'Clear' }))
    expect(screen.getByText('Pick at least one day.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Monday' }))
    expect(screen.queryByText('Pick at least one day.')).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Clear' }))
    await userEvent.click(screen.getByRole('button', { name: 'Once' }))
    expect(screen.queryByText('Pick at least one day.')).not.toBeInTheDocument()
    expect(screen.queryByRole('group', { name: 'Days' })).not.toBeInTheDocument()
  })

  it('still refuses to save a weekly schedule without a day and says why', async () => {
    await openNew()
    await chooseJob()
    await userEvent.click(screen.getByRole('button', { name: 'Clear' }))
    await userEvent.type(screen.getByLabelText('Name'), 'No days')
    await userEvent.click(screen.getByRole('button', { name: 'Create schedule' }))
    expect(await screen.findByText('Choose at least one weekday')).toBeInTheDocument()
    expect(saved()).toHaveLength(0)
  })

  it('shows the Runs as you note and, when editing, that saving makes you the owner', async () => {
    await openNew()
    expect(screen.getByText('Runs as you. If you lose permission to run this job, it pauses itself.')).toBeInTheDocument()
    expect(screen.queryByText('Saving makes you the owner of this schedule.')).not.toBeInTheDocument()
  })
})

describe('the schedule form summary', () => {
  // Fri 27 Nov 2026 08:00 UTC. Only the clock's date is faked, so timers and the network behave.
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date('2026-11-27T08:00:00Z'))
  })
  afterEach(() => vi.useRealTimers())

  const summary = () => within(screen.getByRole('complementary', { name: 'Summary' }))

  it('says in a sentence what will run and when, and lists the first three runs on the chosen clock', async () => {
    await openNew()
    await chooseJob()
    await chooseOption(userEvent, screen.getByLabelText('Time zone'), 'UTC')
    await userEvent.click(screen.getByRole('button', { name: 'Clear' }))
    await userEvent.click(screen.getByRole('button', { name: 'Monday' }))
    await userEvent.click(screen.getByRole('button', { name: 'Wednesday' }))
    await userEvent.clear(screen.getByLabelText('Time'))
    await userEvent.type(screen.getByLabelText('Time'), '20:30')
    expect(summary().getByText('Deploy Backend services from Backend and microservices to hetzner-01, Mon, Wed at 20:30 (UTC).')).toBeInTheDocument()
    const first = within(summary().getByRole('list', { name: 'First runs' })).getAllByRole('listitem')
    expect(first.map((item) => item.textContent)).toEqual(['Mon 30 Nov · 20:30in 3 days', 'Wed 2 Dec · 20:30in 5 days', 'Mon 7 Dec · 20:30in 10 days'])
  })

  it('asks for a day when none is picked', async () => {
    await openNew()
    await chooseJob()
    await userEvent.click(screen.getByRole('button', { name: 'Clear' }))
    expect(summary().getByText('Pick a day to see when it runs.')).toBeInTheDocument()
    expect(summary().getByText(/on no days yet/)).toBeInTheDocument()
  })

  it('describes a one-off with its date and the one time it will run', async () => {
    await openNew()
    await chooseJob()
    await userEvent.click(screen.getByRole('button', { name: 'Once' }))
    await chooseOption(userEvent, screen.getByLabelText('Time zone'), 'UTC')
    await userEvent.type(screen.getByLabelText('Date'), '2026-12-03')
    await userEvent.clear(screen.getByLabelText('Time'))
    await userEvent.type(screen.getByLabelText('Time'), '22:00')
    expect(summary().getByText('Deploy Backend services from Backend and microservices to hetzner-01, once on Thu 3 Dec at 22:00 (UTC).')).toBeInTheDocument()
    expect(within(summary().getByRole('list', { name: 'First runs' })).getByText('Thu 3 Dec · 22:00')).toBeInTheDocument()
  })

  it('shows the problem next to the Save button', async () => {
    await openNew()
    await chooseJob()
    await userEvent.click(screen.getByRole('button', { name: 'Create schedule' }))
    expect(await summary().findByText('Give the schedule a name')).toBeInTheDocument()
  })

  describe('for a job with inputs', () => {
    beforeEach(() => {
      mockState().jobs.find((job) => job.job_id === 'deploy-backend')!.definition!.inputs = [
        { name: 'workers', type: 'integer', title: 'Number of workers', default: '4', min: 0, max: 20 },
        { name: 'reason', type: 'text', title: 'Why', required: true, max_length: 200 },
        { name: 'note', type: 'text', title: 'Note' },
      ]
    })

    it('sends the answers on save, an emptied optional text as the empty text', async () => {
      await openNew()
      await chooseJob()
      await userEvent.type(screen.getByLabelText('Name'), 'Nightly backend')
      await userEvent.type(screen.getByRole('textbox', { name: 'Why' }), 'nightly')
      await userEvent.clear(screen.getByRole('spinbutton', { name: 'Number of workers' }))
      await userEvent.type(screen.getByRole('spinbutton', { name: 'Number of workers' }), '9')
      await userEvent.click(screen.getByRole('button', { name: 'Create schedule' }))
      await waitFor(() => expect(saved()).toHaveLength(1))
      expect(saved()[0]!.body).toMatchObject({ inputs: { workers: 9, reason: 'nightly', note: '' } })
    })

    it('does not save until a required input is answered', async () => {
      await openNew()
      await chooseJob()
      await userEvent.type(screen.getByLabelText('Name'), 'No reason')
      await userEvent.click(screen.getByRole('button', { name: 'Create schedule' }))
      expect(await screen.findByText('Answer Why')).toBeInTheDocument()
      expect(saved()).toHaveLength(0)
    })

    it('marks each input the server names', async () => {
      server.use(
        http.post('/api/v1/schedules', () =>
          HttpResponse.json(
            { error: { code: 'invalid', message: 'x', problems: [{ file: '', line: 0, message: 'input "workers" is 21, must be between 0 and 20' }] } },
            { status: 422 },
          ),
        ),
      )
      await openNew()
      await chooseJob()
      await userEvent.type(screen.getByLabelText('Name'), 'Too many')
      await userEvent.type(screen.getByRole('textbox', { name: 'Why' }), 'r')
      await userEvent.click(screen.getByRole('button', { name: 'Create schedule' }))
      await waitFor(() => expect(screen.getByRole('spinbutton', { name: 'Number of workers' })).toHaveAccessibleDescription(/is 21, must be between 0 and 20/))
    })

    it('loads the stored answers on edit and saves them again', async () => {
      mockState().schedules[0]!.inputs = { workers: '7', reason: 'stored reason', note: '' }
      renderApp(<App />, { route: '/schedules/1/edit', me: scheduleManagerMe })
      await screen.findByRole('button', { name: 'Save changes' })
      await waitFor(() => expect(screen.getByRole('textbox', { name: 'Why' })).toHaveValue('stored reason'))
      expect(screen.getByRole('spinbutton', { name: 'Number of workers' })).toHaveValue(7)
      await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
      await waitFor(() => expect(requests.some((request) => request.method === 'PUT' && request.path === '/api/v1/schedules/1')).toBe(true))
      const put = requests.find((request) => request.method === 'PUT' && request.path === '/api/v1/schedules/1')!
      expect(put.body).toMatchObject({ inputs: { workers: 7, reason: 'stored reason', note: '' } })
    })
  })
})
