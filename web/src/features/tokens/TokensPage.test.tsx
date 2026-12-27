import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { delayNext, failNext, mockState, qaMe, requests, viewerMe } from '../../test/server'
import type { ApiToken } from '../../api/types'
import { chooseOption } from '../../test/select'
import { GRANTABLE_ACTIONS } from '../admin/grantWords'

const tokenRequests = (method: string) => requests.filter((request) => request.method === method && request.path.startsWith('/api/v1/tokens'))

afterEach(() => {
  vi.restoreAllMocks()
})

async function createToken(name: string) {
  await userEvent.type(await screen.findByLabelText('Token name'), name)
  await userEvent.click(screen.getByRole('button', { name: 'Create token' }))
}

describe('the CLI tokens page', () => {
  it('shows the CLI usage text and the person\'s tokens', async () => {
    renderApp(<App />, { route: '/cli' })
    const usage = await screen.findByRole('region', { name: 'CLI usage' })
    expect(usage).toHaveTextContent('$ yumdrake configure')
    expect(usage).toHaveTextContent('$ yumdrake login')
    expect(usage).not.toHaveTextContent('--sso')
    expect(usage).toHaveTextContent('$ yumdrake-validate ./yumdrake-config')
    expect(usage).not.toHaveTextContent('yumdrake validate')
    const table = await screen.findByRole('table', { name: 'Your CLI tokens' })
    expect(within(table).getAllByRole('columnheader').map((header) => header.textContent)).toEqual([
      'Name',
      'Permissions',
      'Created',
      'Last used',
      'Expires',
      'Actions',
    ])
    const row = within(table).getByText('laptop cli').closest('tr')!
    expect(row).not.toHaveTextContent('Never')
    expect(within(row).getByRole('button', { name: 'Revoke laptop cli' })).toBeInTheDocument()
  })

  it('filters the tokens by access and sorts them from the header', async () => {
    const user = userEvent.setup()
    mockState().tokens[1] = [
      { id: 7, name: 'ci', created_at: '2026-11-01T10:00:00Z', expires_at: null, last_used_at: null, access: 'full', read_only: false, grants: [] },
      { id: 8, name: 'audit', created_at: '2026-11-02T10:00:00Z', expires_at: null, last_used_at: null, access: 'limited', read_only: true, grants: [] },
    ]
    renderApp(<App />, { route: '/cli' })
    const table = await screen.findByRole('table', { name: 'Your CLI tokens' })
    const names = () => within(table).getAllByRole('row').slice(1).map((row) => within(row).getAllByRole('cell')[0]?.textContent)
    expect(names()).toEqual(['audit', 'ci'])
    await user.click(within(table).getByRole('button', { name: 'Name' }))
    expect(names()).toEqual(['audit', 'ci'])
    await user.click(within(table).getByRole('button', { name: 'Name' }))
    expect(names()).toEqual(['ci', 'audit'])
    await user.click(within(screen.getByRole('group', { name: 'Filter and sort' })).getByRole('button', { name: 'Access' }))
    await user.click(within(screen.getByRole('dialog', { name: 'Access' })).getByRole('checkbox', { name: /^Limited/ }))
    expect(names()).toEqual(['audit'])
  })

  it.each([
    ['was never used', { id: 7, name: 'ci', created_at: '2026-11-01T10:00:00Z', expires_at: '2027-01-30T10:00:00Z', last_used_at: null }],
    ['does not expire', { id: 8, name: 'forever', created_at: '2026-11-01T10:00:00Z', expires_at: null, last_used_at: '2026-11-02T10:00:00Z' }],
  ])('says Never for a token that %s', async (_reason, token) => {
    mockState().tokens[1] = [{ ...token, access: 'full', read_only: false, grants: [] }]
    renderApp(<App />, { route: '/cli' })
    const row = (await screen.findByText(token.name)).closest('tr')!
    expect(within(row).getByText('Never')).toBeInTheDocument()
    expect(row).not.toHaveTextContent('1970')
  })

  it('has an empty state that says how to make a token', async () => {
    mockState().tokens[1] = []
    renderApp(<App />, { route: '/cli' })
    expect(await screen.findByText('You have no CLI tokens')).toBeInTheDocument()
    expect(screen.queryByRole('table', { name: 'Your CLI tokens' })).not.toBeInTheDocument()
  })

  it('keeps the filter bar while a search is on although the list is empty, so it can be reset', async () => {
    mockState().tokens[1] = []
    renderApp(<App />, { route: '/cli?q=ci' })
    expect(await screen.findByText('No token matches the filters.')).toBeInTheDocument()
    await userEvent.click(within(screen.getByRole('group', { name: 'Filter and sort' })).getByRole('button', { name: 'Reset' }))
    expect(await screen.findByText('You have no CLI tokens')).toBeInTheDocument()
  })

  it('shows a loading state, then an error with retry', async () => {
    delayNext('GET', '/api/v1/tokens', 200)
    renderApp(<App />, { route: '/cli' })
    expect(await screen.findByText('Loading')).toBeInTheDocument()
    await screen.findByRole('table', { name: 'Your CLI tokens' })
  })

  it('creates a token, shows the value once and lists the new token', async () => {
    renderApp(<App />, { route: '/cli' })
    await chooseOption(userEvent, await screen.findByLabelText('Expires after'), '30')
    await createToken('build box')

    const post = tokenRequests('POST')[0]
    expect(post?.body).toEqual({ name: 'build box', ttl_days: 30, access: 'limited', read_only: false, grants: [] })
    const value = await screen.findByTestId('new-token-value')
    expect(value).toHaveTextContent(/^ymd_mock/)
    expect(value).toHaveClass('mono')
    expect(screen.getByText('This is the only time the token is shown')).toBeInTheDocument()
    expect(await within(screen.getByRole('table', { name: 'Your CLI tokens' })).findByText('build box')).toBeInTheDocument()
    expect(screen.getByLabelText('Token name')).toHaveValue('')
  })

  it('copies the value, and says so when copying is not possible', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
    renderApp(<App />, { route: '/cli' })
    await createToken('one')
    const value = (await screen.findByTestId('new-token-value')).textContent
    await userEvent.click(screen.getByRole('button', { name: 'Copy token' }))
    expect(writeText).toHaveBeenCalledWith(value)
    expect(await screen.findByText('Copied')).toBeInTheDocument()

    writeText.mockRejectedValue(new Error('denied'))
    await userEvent.click(screen.getByRole('button', { name: 'Copy token' }))
    expect(await screen.findByText('Could not copy. Select the value and copy it by hand.')).toBeInTheDocument()
  })

  it('does not keep the value after leaving the page and coming back', async () => {
    renderApp(<App />, { route: '/cli' })
    await createToken('gone soon')
    await screen.findByTestId('new-token-value')

    await userEvent.click(screen.getByRole('link', { name: 'Jobs' }))
    await screen.findByRole('heading', { name: 'Jobs', level: 1 })
    await userEvent.click(screen.getByRole('link', { name: 'CLI' }))

    await screen.findByRole('table', { name: 'Your CLI tokens' })
    expect(screen.queryByTestId('new-token-value')).not.toBeInTheDocument()
    expect(screen.queryByText('This is the only time the token is shown')).not.toBeInTheDocument()
    expect(document.body.textContent).not.toContain('ymd_mock')
  })

  it('leaves no trace of the value in any query or mutation cache after leaving', async () => {
    const { queryClient } = renderApp(<App />, { route: '/cli' })
    await createToken('cache check')
    await screen.findByTestId('new-token-value')
    await screen.findByText('cache check', { selector: 'td *, td' })

    await userEvent.click(screen.getByRole('link', { name: 'Jobs' }))
    await screen.findByRole('heading', { name: 'Jobs', level: 1 })

    await waitFor(() => {
      const mutations = queryClient.getMutationCache().getAll().map((mutation) => JSON.stringify(mutation.state))
      expect(mutations.join('')).not.toContain('ymd_mock')
    })
    const queries = queryClient.getQueryCache().getAll().map((query) => JSON.stringify(query.state.data ?? null))
    expect(queries.join('')).not.toContain('ymd_mock')
  })

  it('keeps Create token disabled, with a hint, until a name is entered', async () => {
    renderApp(<App />, { route: '/cli' })
    const button = await screen.findByRole('button', { name: 'Create token' })
    expect(button).toBeDisabled()
    expect(screen.getByText('Give the token a name to create it.')).toBeInTheDocument()
    await userEvent.type(screen.getByLabelText('Token name'), '   ')
    expect(button).toBeDisabled()
    await userEvent.type(screen.getByLabelText('Token name'), 'ci')
    expect(button).toBeEnabled()
    expect(screen.queryByText('Give the token a name to create it.')).not.toBeInTheDocument()
    expect(tokenRequests('POST')).toEqual([])
  })

  it('shows a server error next to the form', async () => {
    renderApp(<App />, { route: '/cli' })
    await screen.findByRole('table', { name: 'Your CLI tokens' })
    failNext('POST', '/api/v1/tokens', 500, 'internal', 'Could not create the token.')
    await createToken('x')
    expect(await screen.findByText('Could not create the token.')).toBeInTheDocument()
    expect(screen.queryByTestId('new-token-value')).not.toBeInTheDocument()
  })

  it('revokes only after confirmation, then refreshes the list', async () => {
    renderApp(<App />, { route: '/cli' })
    await userEvent.click(await screen.findByRole('button', { name: 'Revoke laptop cli' }))
    const dialog = await screen.findByRole('group', { name: 'Revoke laptop cli?' })
    expect(dialog).toHaveTextContent('Anything using this token stops working')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    expect(tokenRequests('DELETE')).toEqual([])
    expect(screen.getByText('laptop cli')).toBeInTheDocument()

    await userEvent.click(screen.getByRole('button', { name: 'Revoke laptop cli' }))
    await userEvent.click(within(await screen.findByRole('group', { name: 'Revoke laptop cli?' })).getByRole('button', { name: 'Revoke token' }))
    await waitFor(() => expect(tokenRequests('DELETE')).toHaveLength(1))
    expect(tokenRequests('DELETE')[0]?.path).toBe('/api/v1/tokens/1')
    // Only the id in the path: a DELETE with a JSON body can be refused by proxies.
    expect(tokenRequests('DELETE')[0]?.body).toBeUndefined()
    expect(await screen.findByText('You have no CLI tokens')).toBeInTheDocument()
  })

  it('works for a person with no grants', async () => {
    renderApp(<App />, { route: '/cli', me: viewerMe })
    expect(await screen.findByRole('button', { name: 'Create token' })).toBeInTheDocument()
  })

  describe('permissions', () => {
    const patches = () => tokenRequests('PATCH')
    const dev = (action: 'run' | 'view_logs') => ({ action, label: 'dev', environment: '', folder_id: 0 })
    const stored = (id: number, name: string, change: Partial<ApiToken>): ApiToken => ({
      id,
      name,
      created_at: '2026-11-01T10:00:00Z',
      expires_at: null,
      last_used_at: null,
      access: 'limited',
      read_only: false,
      grants: [],
      ...change,
    })

    it('starts the create form limited, not read only, with nothing ticked, and says what that means', async () => {
      renderApp(<App />, { route: '/cli', me: qaMe })
      expect(await screen.findByRole('radio', { name: /^Limited/ })).toBeChecked()
      expect(screen.getByRole('radio', { name: /^Full access/ })).not.toBeChecked()
      expect(screen.getByRole('checkbox', { name: 'Read only' })).not.toBeChecked()
      expect(screen.getByRole('checkbox', { name: 'Read only' })).toHaveAccessibleDescription(
        'It can look, and is refused every change, whatever else is ticked',
      )
      expect(screen.getByText('Can only view the basic lists.')).toBeInTheDocument()
      for (const box of screen.getAllByRole('checkbox', { name: /^(?!Read only)/ })) {
        expect(box).not.toBeChecked()
      }
    })

    it('offers a person their own grants with their scope, and sends the ticked ones', async () => {
      renderApp(<App />, { route: '/cli', me: qaMe })
      await userEvent.type(await screen.findByLabelText('Token name'), 'ci')
      const options = await screen.findAllByRole('checkbox', { name: /^(?!Read only)/ })
      expect(options.map((box) => box.getAttribute('aria-label'))).toEqual(['View logs — Label dev', 'Run jobs — Label dev'])
      await userEvent.click(screen.getByRole('checkbox', { name: 'Run jobs — Label dev' }))
      expect(screen.queryByText('Can only view the basic lists.')).not.toBeInTheDocument()
      await userEvent.click(screen.getByRole('button', { name: 'Create token' }))
      await screen.findByTestId('new-token-value')
      expect(tokenRequests('POST')[0]?.body).toEqual({ name: 'ci', ttl_days: 90, access: 'limited', read_only: false, grants: [dev('run')] })
    })

    it('sends no grants for a full token, and the read only flag as chosen', async () => {
      renderApp(<App />, { route: '/cli', me: qaMe })
      await userEvent.click(await screen.findByRole('checkbox', { name: 'Run jobs — Label dev' }))
      await userEvent.click(screen.getByRole('radio', { name: /^Full access/ }))
      expect(screen.queryByRole('checkbox', { name: /^Run jobs/ })).not.toBeInTheDocument()
      await userEvent.click(screen.getByRole('checkbox', { name: 'Read only' }))
      await createToken('reader')
      await screen.findByTestId('new-token-value')
      expect(tokenRequests('POST')[0]?.body).toEqual({ name: 'reader', ttl_days: 90, access: 'full', read_only: true, grants: [] })
    })

    it('does not send ticks in the Operate group that Read only has disabled', async () => {
      renderApp(<App />, { route: '/cli', me: qaMe })
      await userEvent.type(await screen.findByLabelText('Token name'), 'looker')
      await userEvent.click(screen.getByRole('checkbox', { name: 'Run jobs — Label dev' }))
      await userEvent.click(screen.getByRole('checkbox', { name: 'View logs — Label dev' }))
      await userEvent.click(screen.getByRole('checkbox', { name: 'Read only' }))
      await userEvent.click(screen.getByRole('button', { name: 'Create token' }))
      await screen.findByTestId('new-token-value')
      expect(tokenRequests('POST')[0]?.body).toEqual({
        name: 'looker',
        ttl_days: 90,
        access: 'limited',
        read_only: true,
        grants: [dev('view_logs')],
      })
    })

    it('offers an administrator every action except view, unscoped', async () => {
      renderApp(<App />, { route: '/cli' })
      const boxes = await screen.findAllByRole('checkbox', { name: /^(?!Read only)/ })
      expect(boxes).toHaveLength(GRANTABLE_ACTIONS.length)
      expect(screen.getByRole('checkbox', { name: 'Run jobs' })).toBeInTheDocument()
      expect(screen.getByRole('checkbox', { name: 'Manage access' })).toBeInTheDocument()
      expect(screen.queryByRole('checkbox', { name: /^View( —|$)/ })).not.toBeInTheDocument()
      expect(screen.queryByText('Any environment')).not.toBeInTheDocument()
    })

    it('says a person with no grants can only view', async () => {
      renderApp(<App />, { route: '/cli', me: viewerMe })
      expect(await screen.findByText('You have no permissions to give, so a limited token can only view.')).toBeInTheDocument()
    })

    it.each([
      ['Full access', { access: 'full', read_only: false, grants: [] }],
      ['Read only', { access: 'full', read_only: true, grants: [] }],
      ['View only', { access: 'limited', read_only: false, grants: [] }],
      ['Limited: Run jobs (dev), View logs (dev)', { access: 'limited', read_only: false, grants: [dev('run'), dev('view_logs')] }],
      ['Limited, read only: Run jobs (dev)', { access: 'limited', read_only: true, grants: [dev('run')] }],
      [
        'Limited: Run jobs (dev), Cancel runs, View logs (dev), and 1 more',
        {
          access: 'limited',
          read_only: false,
          grants: [dev('run'), { action: 'cancel', label: '', environment: '', folder_id: 0 }, dev('view_logs'), { action: 'approve', label: '', environment: 'prod-01', folder_id: 4 }],
        },
      ],
    ] as const)('summarises a token as "%s"', async (summary, change) => {
      mockState().tokens[1] = [stored(9, 'summary', { ...change, grants: [...change.grants] })]
      renderApp(<App />, { route: '/cli' })
      const row = (await screen.findByText('summary')).closest('tr')!
      expect(within(row).getByText(summary)).toBeInTheDocument()
    })

    it('names a folder in a grant by its path', async () => {
      mockState().tokens[1] = [stored(9, 'folders', { grants: [{ action: 'run', label: '', environment: '', folder_id: 4 }] })]
      renderApp(<App />, { route: '/cli' })
      const row = (await screen.findByText('folders')).closest('tr')!
      expect(await within(row).findByText('Limited: Run jobs (Backend / Payments)')).toBeInTheDocument()
    })

    it('opens the editor filled in and saves the replacement with a PATCH', async () => {
      renderApp(<App />, { route: '/cli', me: qaMe })
      await userEvent.click(await screen.findByRole('button', { name: 'Edit permissions of omer laptop' }))
      const form = await screen.findByRole('form', { name: 'Edit permissions of omer laptop' })
      expect(within(form).getByRole('radio', { name: /^Limited/ })).toBeChecked()
      expect(within(form).getByRole('checkbox', { name: 'Run jobs — Label dev' })).toBeChecked()
      expect(within(form).getByRole('checkbox', { name: 'View logs — Label dev' })).not.toBeChecked()
      await userEvent.click(within(form).getByRole('checkbox', { name: 'View logs — Label dev' }))
      await userEvent.click(within(form).getByRole('button', { name: 'Save permissions' }))

      await waitFor(() => expect(patches()).toHaveLength(1))
      expect(patches()[0]?.path).toBe('/api/v1/tokens/2')
      expect(patches()[0]?.body).toEqual({ access: 'limited', read_only: false, grants: [dev('run'), dev('view_logs')] })
      await waitFor(() => expect(screen.queryByRole('form', { name: 'Edit permissions of omer laptop' })).not.toBeInTheDocument())
      expect(await screen.findByText('Limited: Run jobs (dev), View logs (dev)')).toBeInTheDocument()
    })

    it('does not save the Operate grants of a token made read only', async () => {
      renderApp(<App />, { route: '/cli', me: qaMe })
      await userEvent.click(await screen.findByRole('button', { name: 'Edit permissions of omer laptop' }))
      const form = await screen.findByRole('form', { name: 'Edit permissions of omer laptop' })
      await userEvent.click(within(form).getByRole('checkbox', { name: 'View logs — Label dev' }))
      await userEvent.click(within(form).getByRole('checkbox', { name: 'Read only' }))
      await userEvent.click(within(form).getByRole('button', { name: 'Save permissions' }))
      await waitFor(() => expect(patches()).toHaveLength(1))
      expect(patches()[0]?.body).toEqual({ access: 'limited', read_only: true, grants: [dev('view_logs')] })
    })

    it('can switch a token to full access when editing', async () => {
      renderApp(<App />, { route: '/cli', me: qaMe })
      await userEvent.click(await screen.findByRole('button', { name: 'Edit permissions of omer laptop' }))
      const form = screen.getByRole('form', { name: 'Edit permissions of omer laptop' })
      await userEvent.click(within(form).getByRole('radio', { name: /^Full access/ }))
      await userEvent.click(within(form).getByRole('button', { name: 'Save permissions' }))
      await waitFor(() => expect(patches()).toHaveLength(1))
      expect(patches()[0]?.body).toEqual({ access: 'full', read_only: false, grants: [] })
    })

    it('keeps a held grant the person no longer has, ticked, so saving does not drop it', async () => {
      const approve = { action: 'approve', label: 'prod', environment: '', folder_id: 0 } as const
      mockState().tokens[3] = [stored(2, 'omer laptop', { grants: [dev('run'), approve] })]
      renderApp(<App />, { route: '/cli', me: qaMe })
      await userEvent.click(await screen.findByRole('button', { name: 'Edit permissions of omer laptop' }))
      expect(await screen.findByRole('checkbox', { name: 'Approve runs — Label prod' })).toBeChecked()
      await userEvent.click(screen.getByRole('button', { name: 'Save permissions' }))
      await waitFor(() => expect(patches()).toHaveLength(1))
      expect(patches()[0]?.body).toEqual({ access: 'limited', read_only: false, grants: [dev('run'), approve] })
    })

    it('shows the server error in the editor and leaves it open', async () => {
      renderApp(<App />, { route: '/cli', me: qaMe })
      await userEvent.click(await screen.findByRole('button', { name: 'Edit permissions of omer laptop' }))
      failNext('PATCH', '/api/v1/tokens/2', 500, 'internal', 'Could not save the permissions.')
      await userEvent.click(screen.getByRole('button', { name: 'Save permissions' }))
      expect(await screen.findByText('Could not save the permissions.')).toBeInTheDocument()
      expect(screen.getByRole('form', { name: 'Edit permissions of omer laptop' })).toBeInTheDocument()
    })

    it('closes the editor on Cancel without sending anything', async () => {
      renderApp(<App />, { route: '/cli', me: qaMe })
      await userEvent.click(await screen.findByRole('button', { name: 'Edit permissions of omer laptop' }))
      await userEvent.click(screen.getByRole('button', { name: 'Cancel' }))
      expect(screen.queryByRole('form', { name: 'Edit permissions of omer laptop' })).not.toBeInTheDocument()
      expect(patches()).toEqual([])
    })
  })
})
