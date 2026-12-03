import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { adminMe, mockState, qaMe, requests, scheduleManagerMe } from '../../test/server'
import { chooseOption, optionLabels, optionNamed, selectedValue } from '../../test/select'

const saved = () => requests.filter((request) => request.path === '/api/v1/schedules' && request.method === 'POST')

async function openNew(me = adminMe) {
  const view = renderApp(<App />, { route: '/schedules/new', me })
  await screen.findByRole('button', { name: 'Save schedule' })
  return view
}

async function chooseJob(job = 'deploy-backend') {
  await waitFor(async () => expect(await optionLabels(userEvent, screen.getByLabelText('Job'))).toContain('Backend and microservices'))
  await chooseOption(userEvent, screen.getByLabelText('Job'), job)
  await screen.findAllByText(/Backend services|Portal services|billing/)
}

describe('the schedule form', () => {
  it('defaults the time zone to the browser, and posts a weekly schedule in the API shape the Run form uses', async () => {
    await openNew()
    await chooseJob()
    await userEvent.type(screen.getByLabelText('Name'), 'Nightly backend')
    await userEvent.click(screen.getByRole('button', { name: 'Weekly' }))
    await userEvent.click(screen.getByRole('checkbox', { name: 'Mon' }))
    await userEvent.click(screen.getByRole('checkbox', { name: 'Wed' }))
    await userEvent.clear(screen.getByLabelText('Time'))
    await userEvent.type(screen.getByLabelText('Time'), '20:30')
    expect(selectedValue(screen.getByLabelText('Time zone'))).toBe(Intl.DateTimeFormat().resolvedOptions().timeZone)
    await userEvent.click(screen.getByRole('button', { name: 'Save schedule' }))
    await waitFor(() => expect(saved()).toHaveLength(1))
    expect(saved()[0]!.body).toEqual({
      name: 'Nightly backend',
      job: 'deploy-backend',
      environment: 'hetzner-01',
      selection: { backends: { version: '1.9.4', services: { 'backend-api': '1.9.4' } } },
      kind: 'weekly',
      weekdays: [1, 3],
      time: '20:30',
      timezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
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
    await userEvent.click(screen.getByRole('button', { name: 'Save schedule' }))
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
    await userEvent.click(screen.getByRole('button', { name: 'Save schedule' }))
    expect(await screen.findByText('the time must be in the future')).toBeInTheDocument()
    expect(screen.getByLabelText('Name')).toHaveValue('Past')
  })

  it('on edit, says the editor becomes the owner, loads the schedule, and saves with PUT', async () => {
    renderApp(<App />, { route: '/schedules/1/edit', me: scheduleManagerMe })
    await screen.findByRole('button', { name: 'Save schedule' })
    expect(screen.getByText('Saving makes you the owner of this schedule.')).toBeInTheDocument()
    expect(screen.getByLabelText('Name')).toHaveValue('Weekday evening backend')
    expect(screen.getByLabelText('Time')).toHaveValue('20:00')
    expect(screen.getByLabelText('Job')).toBeDisabled()
    await userEvent.click(screen.getByRole('button', { name: 'Save schedule' }))
    await waitFor(() => expect(mockState().schedules.find((s) => s.id === 1)?.owner_name).toBe('Maya Segal'))
  })

  it('opens from the Run tab with the job, environment and choices already filled in', async () => {
    renderApp(<App />, { route: '/jobs/deploy-backend?tab=run&env=hetzner-02', me: adminMe })
    await userEvent.click(await screen.findByRole('button', { name: 'Schedule…' }))
    await screen.findByRole('button', { name: 'Save schedule' })
    expect(selectedValue(screen.getByLabelText('Job'))).toBe('deploy-backend')
    expect(selectedValue(screen.getByLabelText('Environment'))).toBe('hetzner-02')
  })

  it('hides Schedule… on the Run tab from a person who may run but not schedule', async () => {
    renderApp(<App />, { route: '/jobs/deploy-backend?tab=run', me: qaMe })
    await screen.findByRole('button', { name: 'Run' })
    expect(screen.queryByRole('button', { name: 'Schedule…' })).not.toBeInTheDocument()
  })
})
