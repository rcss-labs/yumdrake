import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { adminMe, devSchedulerMe, mockState, requests, scheduleManagerMe, viewerMe } from '../../test/server'
import { chooseOption } from '../../test/select'

async function open(me = adminMe, route = '/schedules') {
  const view = renderApp(<App />, { route, me })
  await screen.findByRole('table', { name: 'Schedules' })
  return view
}

const rowOf = (name: string) => screen.getByRole('row', { name: new RegExp(name) })

describe('the Schedules list', () => {
  it('shows name, job, environment, when, next, last and owner for each schedule', async () => {
    await open()
    const headers = within(screen.getByRole('table', { name: 'Schedules' }))
      .getAllByRole('columnheader')
      .map((header) => header.textContent)
    expect(headers.slice(0, 7)).toEqual(['Name', 'Job', 'Environment', 'When', 'Next', 'Last', 'Owner'])
    const row = within(rowOf('Weekday evening backend'))
    expect(row.getByText('Backend and microservices')).toBeInTheDocument()
    expect(row.getByText('hetzner-01')).toBeInTheDocument()
    expect(row.getByText('Mon-Fri 20:00 Europe/Berlin')).toBeInTheDocument()
    expect(row.getByText('Dana Levi')).toBeInTheDocument()
    expect(row.getByRole('link', { name: /#104/ })).toHaveAttribute('href', '/runs/104')
  })

  it('shows a paused schedule as paused with its reason, and offers Resume', async () => {
    await open()
    const row = within(rowOf('Stop dev at night'))
    expect(row.getByText('paused')).toBeInTheDocument()
    expect(row.getByText(/owner disabled/)).toBeInTheDocument()
    expect(row.getByRole('button', { name: /Resume/ })).toBeInTheDocument()
  })

  it('offers Pause, Edit and Delete and New schedule to a person who may manage them', async () => {
    await open()
    const row = within(rowOf('Weekday evening backend'))
    expect(row.getByRole('button', { name: /Pause/ })).toBeInTheDocument()
    expect(row.getByRole('link', { name: /Edit/ })).toHaveAttribute('href', '/schedules/1/edit')
    expect(row.getByRole('button', { name: /Delete/ })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'New schedule' })).toHaveAttribute('href', '/schedules/new')
  })

  it('shows buttons only on the rows the person may manage, and no New schedule to someone without the grant', async () => {
    await open(devSchedulerMe)
    expect(within(rowOf('Weekday evening backend')).getByRole('button', { name: /Pause/ })).toBeInTheDocument()
    expect(within(rowOf('Thursday release')).queryByRole('button')).not.toBeInTheDocument() // preprod, not dev
    expect(screen.getByRole('link', { name: 'New schedule' })).toBeInTheDocument()
  })

  it('shows a viewer the schedules and no buttons', async () => {
    await open(viewerMe)
    expect(screen.getAllByRole('row').length).toBeGreaterThan(1)
    expect(screen.queryByRole('button', { name: /Pause|Resume|Delete/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /New schedule|Edit/ })).not.toBeInTheDocument()
  })

  it('filters by state through the server', async () => {
    await open()
    await chooseOption(userEvent, screen.getByLabelText('State'), 'paused')
    await screen.findByText('Stop dev at night')
    expect(screen.queryByText('Weekday evening backend')).not.toBeInTheDocument()
    expect(requests.some((request) => request.path === '/api/v1/schedules' && request.search.includes('state=paused'))).toBe(true)
  })

  it('filters by job, environment and owner too', async () => {
    await open()
    await chooseOption(userEvent, screen.getByLabelText('Environment'), 'preprod-01')
    await screen.findByText('Thursday release')
    expect(screen.queryByText('Weekday evening backend')).not.toBeInTheDocument()
    await chooseOption(userEvent, screen.getByLabelText('Environment'), '')
    await chooseOption(userEvent, screen.getByLabelText('Job'), 'deploy-backend')
    await screen.findByText('Weekday evening backend')
    expect(screen.queryByText('Thursday release')).not.toBeInTheDocument()
    await chooseOption(userEvent, screen.getByLabelText('Job'), '')
    await chooseOption(userEvent, screen.getByLabelText('Owner'), '7')
    await screen.findByText('Thursday release')
    expect(screen.queryByText('Stop dev at night')).not.toBeInTheDocument()
  })

  it('pauses, resumes and deletes through the API after a confirmation for delete', async () => {
    await open(scheduleManagerMe)
    await userEvent.click(within(rowOf('Weekday evening backend')).getByRole('button', { name: /Pause/ }))
    await within(rowOf('Weekday evening backend')).findByText('paused')
    expect(mockState().schedules.find((s) => s.id === 1)?.state).toBe('paused')
    await userEvent.click(within(rowOf('Weekday evening backend')).getByRole('button', { name: /Resume/ }))
    await userEvent.click(within(rowOf('Weekday evening backend')).getByRole('button', { name: /Delete/ }))
    await userEvent.click(await screen.findByRole('button', { name: 'Delete schedule' }))
    await screen.findByRole('table', { name: 'Schedules' })
    expect(mockState().schedules.some((s) => s.id === 1)).toBe(false)
  })
})
