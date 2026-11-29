import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { failNext, knownPassword, requests, viewerMe } from '../../test/server'

const samlMe = { ...viewerMe, source: 'saml' as const }

const passwordPosts = () => requests.filter((request) => request.method === 'POST' && request.path === '/api/v1/me/password')

async function openProfile(me = viewerMe) {
  const user = userEvent.setup()
  const view = renderApp(<App />, { route: '/profile', me })
  await screen.findByRole('heading', { name: 'Profile' })
  return { user, queryClient: view.queryClient }
}

async function fillChange(user: ReturnType<typeof userEvent.setup>, values: { current: string; next: string; repeat: string }) {
  await user.type(screen.getByLabelText('Current password'), values.current)
  await user.type(screen.getByLabelText('New password'), values.next)
  await user.type(screen.getByLabelText('Repeat new password'), values.repeat)
}

describe('the profile page', () => {
  it('shows the change form for a local person', async () => {
    await openProfile(viewerMe)
    const card = screen.getByRole('heading', { name: 'Change password' }).closest('div')!
    expect(within(card).getByLabelText('Current password')).toHaveAttribute('type', 'password')
    expect(screen.getByLabelText('Current password')).toHaveAttribute('autocomplete', 'current-password')
    expect(screen.getByLabelText('New password')).toHaveAttribute('autocomplete', 'new-password')
    expect(screen.getByLabelText('Repeat new password')).toHaveAttribute('type', 'password')
    expect(screen.getByRole('button', { name: 'Change password' })).toBeInTheDocument()
  })

  it('shows the identity provider note and no form for a single sign-on person', async () => {
    await openProfile(samlMe)
    expect(screen.getByText('Your password is managed by your identity provider.')).toBeInTheDocument()
    expect(screen.queryByLabelText('New password')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Change password' })).not.toBeInTheDocument()
  })

  it('does not post when the new passwords do not match', async () => {
    const { user } = await openProfile()
    await fillChange(user, { current: knownPassword, next: 'a-new-long-password', repeat: 'a-different-password' })
    await user.click(screen.getByRole('button', { name: 'Change password' }))
    expect(await screen.findByText('The new passwords do not match')).toBeInTheDocument()
    expect(passwordPosts()).toEqual([])
  })

  it('does not post when the new password is shorter than 12 characters', async () => {
    const { user } = await openProfile()
    await fillChange(user, { current: knownPassword, next: 'too-short', repeat: 'too-short' })
    await user.click(screen.getByRole('button', { name: 'Change password' }))
    expect(await screen.findByText('Use at least 12 characters')).toBeInTheDocument()
    expect(passwordPosts()).toEqual([])
  })

  it('posts the exact body, clears the fields, shows the success note and keeps the password out of the mutation cache', async () => {
    const { user, queryClient } = await openProfile()
    await fillChange(user, { current: knownPassword, next: 'a-new-long-password', repeat: 'a-new-long-password' })
    await user.click(screen.getByRole('button', { name: 'Change password' }))

    expect(await screen.findByText('Your password was changed. Your other sessions were signed out.')).toBeInTheDocument()
    expect(passwordPosts()[0]?.body).toEqual({ current_password: knownPassword, new_password: 'a-new-long-password' })
    expect(screen.getByLabelText('Current password')).toHaveValue('')
    expect(screen.getByLabelText('New password')).toHaveValue('')
    expect(screen.getByLabelText('Repeat new password')).toHaveValue('')
    await waitFor(() => {
      expect(JSON.stringify(queryClient.getMutationCache().getAll().map((mutation) => mutation.state))).not.toContain('a-new-long-password')
    })
  })

  it('shows the server message when the current password is wrong', async () => {
    const { user } = await openProfile()
    failNext('POST', '/api/v1/me/password', 400, 'invalid', 'the current password is wrong')
    await fillChange(user, { current: 'not-my-password', next: 'a-new-long-password', repeat: 'a-new-long-password' })
    await user.click(screen.getByRole('button', { name: 'Change password' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('the current password is wrong')
  })
})
