import { screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it } from 'vitest'
import { App } from '../App'
import { renderApp } from '../test/render'
import { failNext, requests } from '../test/server'

const token = 'A'.repeat(43)
const redeems = () => requests.filter((request) => request.method === 'POST' && request.path === '/api/v1/auth/password-reset')

afterEach(() => {
  window.history.replaceState(null, '', '/')
})

async function openResetPage(hash: string) {
  window.history.replaceState(null, '', `/reset-password${hash}`)
  const user = userEvent.setup()
  renderApp(<App />, { route: '/reset-password', me: null })
  await screen.findByRole('heading', { name: 'Set a new password' })
  return user
}

async function fillAndSubmit(user: ReturnType<typeof userEvent.setup>, password: string) {
  await user.type(screen.getByLabelText('New password'), password)
  await user.type(screen.getByLabelText('Repeat new password'), password)
  await user.click(screen.getByRole('button', { name: 'Set password' }))
}

describe('the reset password page', () => {
  it('reads the token from the fragment and posts it with the new password', async () => {
    const user = await openResetPage(`#${token}`)
    await fillAndSubmit(user, 'a-new-long-password')
    expect(await screen.findByText('Your password was set. You can now sign in.')).toBeInTheDocument()
    expect(redeems()[0]?.body).toEqual({ token, new_password: 'a-new-long-password' })
    expect(screen.getByRole('link', { name: 'Sign in' })).toHaveAttribute('href', '/sign-in')
  })

  it('removes the token from the address bar once the page is shown', async () => {
    await openResetPage(`#${token}`)
    expect(window.location.pathname).toBe('/reset-password')
    expect(window.location.hash).toBe('')
    expect(window.location.href).not.toContain(token)
  })

  it('shows the generic message when the server refuses the link', async () => {
    const user = await openResetPage(`#${token}`)
    failNext('POST', '/api/v1/auth/password-reset', 400, 'invalid', 'this reset link is invalid, used or expired')
    await fillAndSubmit(user, 'a-new-long-password')
    expect(await screen.findByRole('alert')).toHaveTextContent('this reset link is invalid, used or expired')
  })

  it('says the link is incomplete when there is no fragment, and offers no form', async () => {
    window.history.replaceState(null, '', '/reset-password')
    renderApp(<App />, { route: '/reset-password', me: null })
    expect(await screen.findByText('This reset link is incomplete. Ask an administrator for a new one.')).toBeInTheDocument()
    expect(screen.queryByLabelText('New password')).not.toBeInTheDocument()
  })
})
