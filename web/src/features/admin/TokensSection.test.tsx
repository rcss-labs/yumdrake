import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { chooseOption } from '../../test/select'
import { renderApp } from '../../test/render'
import { accessManagerMe, adminMe, failNext, mockState, requests } from '../../test/server'
import type { Me } from '../../api/types'
import { GRANTABLE_ACTIONS } from './grantWords'

async function openTokens(me: Me = adminMe) {
  const user = userEvent.setup()
  renderApp(<App />, { route: '/admin/tokens', me })
  await screen.findByRole('table', { name: 'CLI tokens' })
  return user
}

const rowOf = (name: string) => screen.getByRole('row', { name: new RegExp(name) })
const revokes = () => requests.filter((r) => r.method === 'DELETE' && r.path.startsWith('/api/v1/admin/tokens/'))

describe('the CLI tokens section', () => {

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

  it('filters by state and sorts by a column header', async () => {
    const user = await openTokens()
    const tokenNames = () => screen.getAllByRole('row').slice(1).map((row) => within(row).getAllByRole('cell')[1]?.textContent)
    await user.click(within(screen.getByRole('group', { name: 'Filter and sort' })).getByRole('button', { name: 'Status' }))
    await user.click(within(screen.getByRole('dialog', { name: 'Status' })).getByRole('checkbox', { name: /^Expired/ }))
    expect(tokenNames()).toEqual(['old pipeline'])
    await user.keyboard('{Escape}')
    await user.click(screen.getByRole('button', { name: 'Reset' }))
    await user.click(screen.getByRole('button', { name: 'Token name' }))
    const ascending = tokenNames()
    expect(ascending).toEqual([...ascending].sort())
    await user.click(screen.getByRole('button', { name: 'Token name' }))
    expect(tokenNames()).toEqual([...ascending].reverse())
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

  describe('permissions', () => {
    const patches = () => requests.filter((r) => r.method === 'PATCH' && r.path.startsWith('/api/v1/admin/tokens/'))
    const serviceTokenPosts = () => requests.filter((r) => r.method === 'POST' && r.path === '/api/v1/admin/users/4/tokens')

    it('summarises what each token can do', async () => {
      await openTokens()
      expect(within(rowOf('laptop cli')).getByText('Full access')).toBeInTheDocument()
      expect(within(rowOf('omer laptop')).getByText('Limited: Run jobs (dev)')).toBeInTheDocument()
      expect(within(rowOf('ci deploy')).getByText('View only')).toBeInTheDocument()
      expect(within(rowOf('old pipeline')).getByText('Full access')).toBeInTheDocument()
    })

    it('summarises a read only token', async () => {
      mockState().tokens[1] = [{ ...mockState().tokens[1]![0]!, read_only: true }]
      await openTokens()
      expect(within(rowOf('laptop cli')).getByText('Read only')).toBeInTheDocument()
    })

    it('offers Edit permissions on service account tokens only', async () => {
      await openTokens()
      expect(within(rowOf('ci deploy')).getByRole('button', { name: 'Edit permissions of ci deploy of ci-pipeline' })).toBeInTheDocument()
      expect(within(rowOf('laptop cli')).queryByRole('button', { name: /Edit permissions/ })).not.toBeInTheDocument()
      expect(within(rowOf('omer laptop')).queryByRole('button', { name: /Edit permissions/ })).not.toBeInTheDocument()
    })

    it('offers no edit to someone who is not an administrator', async () => {
      await openTokens(accessManagerMe)
      expect(screen.queryByRole('button', { name: /Edit permissions/ })).not.toBeInTheDocument()
      expect(screen.queryByRole('form', { name: 'Create a service account token' })).not.toBeInTheDocument()
    })

    it('edits a service account token with every action on offer and saves with a PATCH', async () => {
      const user = await openTokens()
      await user.click(screen.getByRole('button', { name: 'Edit permissions of ci deploy of ci-pipeline' }))
      const form = await screen.findByRole('form', { name: 'Edit permissions of ci deploy' })
      expect(within(form).getAllByRole('checkbox', { name: /^(?!Read only)/ })).toHaveLength(GRANTABLE_ACTIONS.length)
      await user.click(within(form).getByRole('checkbox', { name: 'Run jobs' }))
      await user.click(within(form).getByRole('checkbox', { name: 'View logs' }))
      await user.click(within(form).getByRole('checkbox', { name: 'Read only' }))
      await user.click(within(form).getByRole('button', { name: 'Save permissions' }))

      await waitFor(() => expect(patches()).toHaveLength(1))
      expect(patches()[0]?.path).toBe('/api/v1/admin/tokens/3')
      expect(patches()[0]?.body).toEqual({
        access: 'limited',
        read_only: true,
        grants: [{ action: 'view_logs', label: '', environment: '', folder_id: 0 }],
      })
      expect(await within(rowOf('ci deploy')).findByText('Limited, read only: View logs')).toBeInTheDocument()
    })

    it('keeps a held scoped grant ticked when editing', async () => {
      const held = { action: 'run', label: 'prod', environment: '', folder_id: 4 } as const
      mockState().tokens[4]![0]!.grants = [held]
      const user = await openTokens()
      await user.click(screen.getByRole('button', { name: 'Edit permissions of ci deploy of ci-pipeline' }))
      expect(await screen.findByRole('checkbox', { name: 'Run jobs — Label prod, Folder Backend / Payments' })).toBeChecked()
      await user.click(screen.getByRole('button', { name: 'Save permissions' }))
      await waitFor(() => expect(patches()).toHaveLength(1))
      expect(patches()[0]?.body).toEqual({ access: 'limited', read_only: false, grants: [held] })
    })

    it('says why when saving fails', async () => {
      const user = await openTokens()
      await user.click(screen.getByRole('button', { name: 'Edit permissions of ci deploy of ci-pipeline' }))
      failNext('PATCH', '/api/v1/admin/tokens/3', 500, 'internal', 'Could not save the permissions.')
      await user.click(screen.getByRole('button', { name: 'Save permissions' }))
      expect(await screen.findByText('Could not save the permissions.')).toBeInTheDocument()
    })

    it('creates a service account token with the chosen permissions and shows the value once', async () => {
      const user = await openTokens()
      const form = await screen.findByRole('form', { name: 'Create a service account token' })
      await chooseOption(user, within(form).getByLabelText('Service account'), 'ci-pipeline')
      await user.type(within(form).getByLabelText('Token name'), 'nightly')
      await user.click(within(form).getByRole('checkbox', { name: 'Run jobs' }))
      await user.click(within(form).getByRole('button', { name: 'Create token' }))

      expect(await screen.findByTestId('new-service-token-value')).toHaveTextContent(/^ymd_mock/)
      expect(serviceTokenPosts()[0]?.body).toEqual({
        name: 'nightly',
        ttl_days: 90,
        access: 'limited',
        read_only: false,
        grants: [{ action: 'run', label: '', environment: '', folder_id: 0 }],
      })
      expect(await screen.findByRole('row', { name: /nightly/ })).toBeInTheDocument()
    })

    it('sends no grants for a full service account token', async () => {
      const user = await openTokens()
      const form = await screen.findByRole('form', { name: 'Create a service account token' })
      await chooseOption(user, within(form).getByLabelText('Service account'), 'ci-pipeline')
      await user.type(within(form).getByLabelText('Token name'), 'full one')
      await user.click(within(form).getByRole('radio', { name: /^Full access/ }))
      await user.click(within(form).getByRole('button', { name: 'Create token' }))
      await screen.findByTestId('new-service-token-value')
      expect(serviceTokenPosts()[0]?.body).toMatchObject({ access: 'full', read_only: false, grants: [] })
    })

    it('asks for an account and a name before sending anything', async () => {
      const user = await openTokens()
      const form = await screen.findByRole('form', { name: 'Create a service account token' })
      await user.click(within(form).getByRole('button', { name: 'Create token' }))
      expect(await within(form).findByText('Choose a service account')).toBeInTheDocument()
      expect(within(form).getByText('Enter a name for the token')).toBeInTheDocument()
      expect(serviceTokenPosts()).toEqual([])
    })
  })
})
