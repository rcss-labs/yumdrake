import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { chooseOption, selectedValue } from '../../test/select'
import { connectionsManagerMe, failNext, mockState, requests, viewerMe } from '../../test/server'

async function openSection(me = connectionsManagerMe) {
  const rendered = renderApp(<App />, { route: '/admin/general', me })
  await screen.findByLabelText('Default time zone')
  return rendered
}

const puts = () => requests.filter((request) => request.method === 'PUT' && request.path === '/api/v1/settings/general')

describe('the General section', () => {
  it('shows the stored settings', async () => {
    mockState().general = { week_start: 'monday', default_timezone: 'Asia/Jerusalem' }
    await openSection()
    await waitFor(() => expect(selectedValue(screen.getByLabelText('Default time zone'))).toBe('Asia/Jerusalem'))
    expect(screen.getByRole('button', { name: 'Monday' })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('button', { name: 'Sunday' })).toHaveAttribute('aria-pressed', 'false')
  })

  it('saves a new first day and zone', async () => {
    await openSection()
    await userEvent.click(screen.getByRole('button', { name: 'Monday' }))
    await chooseOption(userEvent, screen.getByLabelText('Default time zone'), 'Asia/Jerusalem')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('Settings saved')).toBeInTheDocument()
    expect(puts()[0]!.body).toEqual({ week_start: 'monday', default_timezone: 'Asia/Jerusalem' })
    expect(mockState().general).toEqual({ week_start: 'monday', default_timezone: 'Asia/Jerusalem' })
  })

  it('shows the server\'s reason when it refuses the settings', async () => {
    await openSection()
    failNext('PUT', '/api/v1/settings/general', 400, 'invalid', 'default_timezone is not a known time zone')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('default_timezone is not a known time zone')).toBeInTheDocument()
    expect(screen.queryByText('Settings saved')).not.toBeInTheDocument()
  })

  it('is not offered to someone without manage_connections', async () => {
    renderApp(<App />, { route: '/admin/general', me: viewerMe })
    expect(await screen.findByRole('heading', { level: 1 })).toBeInTheDocument()
    expect(screen.queryByLabelText('Default time zone')).not.toBeInTheDocument()
  })
})
