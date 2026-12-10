import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { failNext, mockState, qaMe, requests } from '../../test/server'

const confirmRequests = () => requests.filter((request) => request.path === '/api/v1/cli/login/confirm')
const lookupRequests = () => requests.filter((request) => request.path === '/api/v1/cli/login/request')
const CONFIRM_LABEL = 'Confirm this sign-in for the command line'

function startDevice() {
  mockState().devices['device-code-1'] = {
    userCode: 'KQ7M2X11',
    confirmedBy: null,
    tokenIssued: false,
    requestedFrom: '203.0.113.7',
    userAgent: 'yumdrake/1.2',
    startedAt: Date.now() - 42_000,
  }
}

async function lookUp(code: string) {
  await userEvent.type(await screen.findByLabelText('Sign-in code'), code)
  await userEvent.click(screen.getByRole('button', { name: 'Show who is asking' }))
}

describe('the device confirm page', () => {
  it('asks for the code and offers no Confirm button yet', async () => {
    renderApp(<App />, { route: '/cli/confirm' })
    expect(await screen.findByLabelText('Sign-in code')).toHaveValue('')
    expect(screen.queryByRole('button', { name: CONFIRM_LABEL })).not.toBeInTheDocument()
    expect(lookupRequests()).toEqual([])
    expect(confirmRequests()).toEqual([])
  })

  it('ignores a code in the address', async () => {
    startDevice()
    renderApp(<App />, { route: '/cli/confirm?code=KQ7M2X11' })
    expect(await screen.findByLabelText('Sign-in code')).toHaveValue('')
    expect(screen.queryByText('KQ7M2X11')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: CONFIRM_LABEL })).not.toBeInTheDocument()
    expect(lookupRequests()).toEqual([])
    expect(confirmRequests()).toEqual([])
  })

  it('shows requester details before Confirm', async () => {
    startDevice()
    renderApp(<App />, { route: '/cli/confirm' })
    await lookUp('kq7m2x11')

    expect(await screen.findByText('203.0.113.7')).toBeInTheDocument()
    expect(screen.getByText('yumdrake/1.2')).toBeInTheDocument()
    expect(screen.getByText(/\d+ seconds ago/)).toBeInTheDocument()
    expect(screen.getByText(/someone who sends you a code is trying to sign in as you/i)).toBeInTheDocument()
    expect(lookupRequests()[0]?.search).toBe('?user_code=KQ7M2X11')
    expect(confirmRequests()).toEqual([])
    expect(screen.getByRole('button', { name: CONFIRM_LABEL })).toBeEnabled()
  })

  it('says unknown when the server has no address or client', async () => {
    startDevice()
    mockState().devices['device-code-1']!.requestedFrom = ''
    mockState().devices['device-code-1']!.userAgent = ''
    renderApp(<App />, { route: '/cli/confirm' })
    await lookUp('KQ7M2X11')
    expect(await screen.findAllByText('unknown')).toHaveLength(2)
  })

  it('confirms the code that was looked up', async () => {
    startDevice()
    renderApp(<App />, { route: '/cli/confirm' })
    await lookUp('KQ7M2X11')
    await userEvent.click(await screen.findByRole('button', { name: CONFIRM_LABEL }))

    expect(await screen.findByText(/You can return to the terminal/)).toBeInTheDocument()
    expect(confirmRequests()).toHaveLength(1)
    expect(confirmRequests()[0]?.body).toEqual({ user_code: 'KQ7M2X11', access: 'limited', read_only: false, grants: [] })
    expect(screen.queryByRole('button', { name: CONFIRM_LABEL })).not.toBeInTheDocument()
    expect(mockState().devices['device-code-1']?.confirmedBy).not.toBeNull()
  })

  it('hides Confirm again when the code is edited after the lookup', async () => {
    startDevice()
    renderApp(<App />, { route: '/cli/confirm' })
    await lookUp('KQ7M2X11')
    await screen.findByRole('button', { name: CONFIRM_LABEL })
    await userEvent.type(screen.getByLabelText('Sign-in code'), '2')
    expect(screen.queryByRole('button', { name: CONFIRM_LABEL })).not.toBeInTheDocument()
  })

  it('shows the server\'s message for an unknown code and offers no Confirm', async () => {
    renderApp(<App />, { route: '/cli/confirm' })
    await lookUp('NOPE0000')
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: CONFIRM_LABEL })).not.toBeInTheDocument()
    expect(confirmRequests()).toEqual([])
  })

  it('shows the server\'s message when the confirm is refused, and allows another try', async () => {
    startDevice()
    renderApp(<App />, { route: '/cli/confirm' })
    await lookUp('KQ7M2X11')
    const button = await screen.findByRole('button', { name: CONFIRM_LABEL })
    failNext('POST', '/api/v1/cli/login/confirm', 404, 'not_found', 'That code has expired. Run the sign-in again.')
    await userEvent.click(button)
    expect(await screen.findByRole('alert')).toHaveTextContent('That code has expired. Run the sign-in again.')
    expect(screen.queryByText(/You can return to the terminal/)).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: CONFIRM_LABEL })).toBeEnabled()
  })

  it('shows the permission choices only after the lookup, limited by default', async () => {
    startDevice()
    renderApp(<App />, { route: '/cli/confirm' })
    expect(screen.queryByRole('radio', { name: /^Limited/ })).not.toBeInTheDocument()
    await lookUp('KQ7M2X11')
    expect(await screen.findByRole('radio', { name: /^Limited/ })).toBeChecked()
    expect(screen.getByRole('checkbox', { name: 'Read only' })).not.toBeChecked()
    expect(screen.getByText('Can only view the basic lists.')).toBeInTheDocument()
  })

  it('sends the chosen permissions with the confirmation', async () => {
    startDevice()
    renderApp(<App />, { route: '/cli/confirm', me: qaMe })
    await lookUp('KQ7M2X11')
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Run jobs — Label dev' }))
    await userEvent.click(screen.getByRole('checkbox', { name: 'View logs — Label dev' }))
    await userEvent.click(screen.getByRole('checkbox', { name: 'Read only' }))
    await userEvent.click(screen.getByRole('button', { name: CONFIRM_LABEL }))

    expect(await screen.findByText(/You can return to the terminal/)).toBeInTheDocument()
    expect(confirmRequests()[0]?.body).toEqual({
      user_code: 'KQ7M2X11',
      access: 'limited',
      read_only: true,
      grants: [{ action: 'view_logs', label: 'dev', environment: '', folder_id: 0 }],
    })
    expect(mockState().devices['device-code-1']?.permissions?.read_only).toBe(true)
  })

  it('puts the summary and the confirm button together', async () => {
    startDevice()
    renderApp(<App />, { route: '/cli/confirm', me: qaMe })
    await lookUp('KQ7M2X11')
    const summary = (await screen.findByText('This token')).closest('aside')!
    expect(within(summary).getByRole('button', { name: CONFIRM_LABEL })).toBeInTheDocument()
  })

  it('sends a full token with no grants when full access is chosen', async () => {
    startDevice()
    renderApp(<App />, { route: '/cli/confirm', me: qaMe })
    await lookUp('KQ7M2X11')
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Run jobs — Label dev' }))
    await userEvent.click(screen.getByRole('radio', { name: /^Full access/ }))
    await userEvent.click(screen.getByRole('button', { name: CONFIRM_LABEL }))
    await screen.findByText(/You can return to the terminal/)
    expect(confirmRequests()[0]?.body).toEqual({ user_code: 'KQ7M2X11', access: 'full', read_only: false, grants: [] })
  })
})
