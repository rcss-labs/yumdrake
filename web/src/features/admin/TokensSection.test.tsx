import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { accessManagerMe, adminMe, connectionsManagerMe, failNext, mockState, requests } from '../../test/server'
import type { Me } from '../../api/types'

async function openTokens(me: Me = adminMe) {
  const user = userEvent.setup()
  renderApp(<App />, { route: '/admin/tokens', me })
  await screen.findByRole('table', { name: 'CLI tokens' })
  return user
}

const rowOf = (name: string) => screen.getByRole('row', { name: new RegExp(name) })
const revokes = () => requests.filter((r) => r.method === 'DELETE' && r.path.startsWith('/api/v1/admin/tokens/'))

describe('the CLI tokens section', () => {
  it('is a tab after Users, for people with manage_access only', async () => {
    await openTokens(accessManagerMe)
    const tabs = within(screen.getByRole('tablist', { name: 'Admin sections' })).getAllByRole('tab')
    expect(tabs.map((tab) => tab.textContent).slice(0, 2)).toEqual(['Users', 'CLI tokens'])
  })

  it('is not offered to someone without manage_access', async () => {
    renderApp(<App />, { route: '/admin/aws', me: connectionsManagerMe })
    const list = await screen.findByRole('tablist', { name: 'Admin sections' })
    expect(within(list).queryByRole('tab', { name: 'CLI tokens' })).not.toBeInTheDocument()
  })

  it('lists every active token with its owner, last use and expiry', async () => {
    await openTokens()
    const laptop = within(rowOf('omer laptop'))
    expect(laptop.getByText('Omer Katz')).toBeInTheDocument()
    expect(laptop.getByText('omer@example.com')).toBeInTheDocument()
    expect(laptop.queryByText('service')).not.toBeInTheDocument()
    expect(laptop.getByText('never')).toBeInTheDocument() // never used
    const deploy = within(rowOf('ci deploy'))
    expect(deploy.getByText('ci-pipeline')).toBeInTheDocument()
    expect(deploy.getByText('service')).toBeInTheDocument()
    expect(deploy.getByText('does not expire')).toBeInTheDocument()
    expect(deploy.queryByText('expired')).not.toBeInTheDocument()
    const old = within(rowOf('old pipeline'))
    expect(old.getByText('expired')).toBeInTheDocument()
    expect(within(rowOf('laptop cli')).getByText('Dana Levi')).toBeInTheDocument()
  })

  it('filters by owner name, owner email and token name', async () => {
    const user = await openTokens()
    const search = screen.getByRole('searchbox', { name: 'Search tokens' })
    await user.type(search, 'omer')
    expect(screen.getByRole('row', { name: /omer laptop/ })).toBeInTheDocument()
    expect(screen.queryByRole('row', { name: /ci deploy/ })).not.toBeInTheDocument()
    await user.clear(search)
    await user.type(search, 'DANA@EXAMPLE')
    expect(screen.getByRole('row', { name: /laptop cli/ })).toBeInTheDocument()
    expect(screen.queryByRole('row', { name: /omer laptop/ })).not.toBeInTheDocument()
    await user.clear(search)
    await user.type(search, 'pipeline')
    expect(screen.getByRole('row', { name: /old pipeline/ })).toBeInTheDocument()
    await user.clear(search)
    await user.type(search, 'no such thing')
    expect(screen.getByText('No tokens match.')).toBeInTheDocument()
  })

  it('shows an empty state when there are no active tokens', async () => {
    mockState().tokens = {}
    renderApp(<App />, { route: '/admin/tokens', me: adminMe })
    expect(await screen.findByText('No active tokens.')).toBeInTheDocument()
  })

  it('hides Revoke on an administrator\'s token from someone who is not an administrator', async () => {
    await openTokens(accessManagerMe)
    expect(within(rowOf('laptop cli')).queryByRole('button', { name: /Revoke/ })).not.toBeInTheDocument()
    expect(within(rowOf('omer laptop')).getByRole('button', { name: 'Revoke omer laptop of Omer Katz' })).toBeInTheDocument()
  })

  it('shows Revoke on every token to an administrator', async () => {
    await openTokens(adminMe)
    expect(within(rowOf('laptop cli')).getByRole('button', { name: 'Revoke laptop cli of Dana Levi' })).toBeInTheDocument()
  })

  it('shows "does not expire" for a token without an expiry, and "never" for one never used', async () => {
    await openTokens()
    expect(within(rowOf('ci deploy')).getByText('does not expire')).toBeInTheDocument()
    expect(within(rowOf('omer laptop')).getByText('never')).toBeInTheDocument()
  })

  it('asks before revoking, and Go back leaves the token alone', async () => {
    const user = await openTokens()
    await user.click(screen.getByRole('button', { name: 'Revoke ci deploy of ci-pipeline' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('Revoke ci deploy of ci-pipeline?')).toBeInTheDocument()
    expect(within(dialog).getByText('Anything using it stops working straight away.')).toBeInTheDocument()
    await user.click(within(dialog).getByRole('button', { name: 'Go back' }))
    expect(revokes()).toHaveLength(0)
    expect(screen.getByRole('row', { name: /ci deploy/ })).toBeInTheDocument()
  })

  it('revokes after confirming and the row goes away', async () => {
    const user = await openTokens()
    await user.click(screen.getByRole('button', { name: 'Revoke omer laptop of Omer Katz' }))
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Revoke token' }))
    await waitFor(() => expect(screen.queryByRole('row', { name: /omer laptop/ })).not.toBeInTheDocument())
    expect(revokes().map((r) => r.path)).toEqual(['/api/v1/admin/tokens/2'])
    expect(screen.getByRole('row', { name: /ci deploy/ })).toBeInTheDocument()
  })

  it('says why when the revoke fails', async () => {
    const user = await openTokens()
    failNext('DELETE', '/api/v1/admin/tokens/2', 404, 'not_found', 'token not found')
    await user.click(screen.getByRole('button', { name: 'Revoke omer laptop of Omer Katz' }))
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Revoke token' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('token not found')
  })
})
