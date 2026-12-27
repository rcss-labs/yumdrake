import type { QueryClient } from '@tanstack/react-query'
import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { connectionsManagerMe, failNext, mockState, requests } from '../../test/server'

const route = '/admin/terraducktel'
const path = '/api/v1/admin/terraducktel-connections'
const newKey = 'tdt_secretvalue9Z'

async function openList() {
  const rendered = renderApp(<App />, { route, me: connectionsManagerMe })
  await screen.findByRole('table', { name: 'TerraDuckTel connections' })
  return rendered
}

async function openForm() {
  const rendered = await openList()
  await userEvent.click(screen.getByRole('button', { name: 'Add connection' }))
  return rendered
}

/** Every mutation the query client still remembers, with its variables and data, as one string. */
function rememberedMutations(queryClient: QueryClient) {
  return JSON.stringify(queryClient.getMutationCache().getAll().map((mutation) => [mutation.state.variables, mutation.state.data]))
}

function lastRequest(method: string, requestPath: string) {
  const matching = requests.filter((request) => request.method === method && request.path === requestPath)
  return matching[matching.length - 1]
}

describe('the TerraDuckTel section', () => {
  it('lists connections with the masked key, URL, labels and timeouts', async () => {
    await openList()
    const prod = screen.getByRole('row', { name: /tdt-prod/ })
    expect(within(prod).getByText('https://tdt.example.com')).toBeInTheDocument()
    expect(within(prod).getByText('tdt_…x7Qa')).toBeInTheDocument()
    expect(within(prod).getByText('prod, staging')).toBeInTheDocument()
    expect(within(prod).getByText('Plan 30 min, approval 24 h, apply 1 h')).toBeInTheDocument()
    const lab = screen.getByRole('row', { name: /tdt-lab/ })
    expect(within(lab).getByText('None')).toBeInTheDocument()
  })

  it('filters by allowed label and sorts by a column header', async () => {
    const user = userEvent.setup()
    await openList()
    const connectionNames = () => screen.getAllByRole('row').slice(1).map((row) => within(row).getAllByRole('cell')[0]?.textContent)
    expect(connectionNames()).toEqual(['tdt-lab', 'tdt-prod'])
    await user.click(within(screen.getByRole('group', { name: 'Filter and sort' })).getByRole('button', { name: 'Label' }))
    await user.click(within(screen.getByRole('dialog', { name: 'Label' })).getByRole('checkbox', { name: /^prod/ }))
    expect(connectionNames()).toEqual(['tdt-prod'])
    await user.keyboard('{Escape}')
    await user.click(screen.getByRole('button', { name: 'Reset' }))
    await user.click(screen.getByRole('button', { name: 'Name' }))
    expect(connectionNames()).toEqual(['tdt-prod', 'tdt-lab'])
  })

  it('shows an empty state that says how to connect', async () => {
    mockState().terraDuckTelConnections.length = 0
    renderApp(<App />, { route, me: connectionsManagerMe })
    expect(await screen.findByText('No TerraDuckTel connections')).toBeInTheDocument()
    expect(screen.getByText(/Connect a TerraDuckTel server/)).toBeInTheDocument()
  })

  it('adds a connection, sends the key as a secret field and clears it afterwards', async () => {
    const { queryClient } = await openForm()
    await userEvent.type(screen.getByLabelText('Name'), 'tdt-new')
    await userEvent.type(screen.getByLabelText('URL'), 'https://tdt.new.example.com')
    const key = screen.getByLabelText('API key')
    expect(key).toHaveAttribute('type', 'password')
    expect(key).toHaveAttribute('autocomplete', 'off')
    await userEvent.type(key, newKey)
    await userEvent.type(screen.getByLabelText('Allowed labels'), 'prod, staging')
    await userEvent.type(screen.getByLabelText('Plan timeout (minutes)'), '45')
    await userEvent.type(screen.getByLabelText('Approval timeout (minutes)'), '1440')
    await userEvent.type(screen.getByLabelText('Apply timeout (minutes)'), '60')
    expect(screen.getByText(/Use an apply-tier key with a workspace allowlist and an expiry/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Save connection' }))
    expect(await screen.findByRole('row', { name: /tdt-new/ })).toBeInTheDocument()
    expect(lastRequest('POST', path)?.body).toEqual({
      name: 'tdt-new',
      url: 'https://tdt.new.example.com',
      key: newKey,
      allowed_labels: ['prod', 'staging'],
      plan_timeout_seconds: 2700,
      approval_timeout_seconds: 86400,
      apply_timeout_seconds: 3600,
    })
    await waitFor(() => expect(rememberedMutations(queryClient)).not.toContain(newKey))
  })

  it('sends zero for blank timeouts so the server applies its defaults', async () => {
    await openForm()
    await userEvent.type(screen.getByLabelText('Name'), 'tdt-defaults')
    await userEvent.type(screen.getByLabelText('URL'), 'https://tdt.example.com')
    await userEvent.type(screen.getByLabelText('API key'), newKey)
    await userEvent.click(screen.getByRole('button', { name: 'Save connection' }))
    await screen.findByRole('row', { name: /tdt-defaults/ })
    expect(lastRequest('POST', path)?.body).toMatchObject({
      plan_timeout_seconds: 0,
      approval_timeout_seconds: 0,
      apply_timeout_seconds: 0,
    })
  })

  it('shows the server message for a rejected key on the form', async () => {
    await openForm()
    failNext('POST', path, 400, 'invalid', 'key must start with "tdt_"')
    await userEvent.type(screen.getByLabelText('Name'), 'tdt-bad')
    await userEvent.type(screen.getByLabelText('URL'), 'https://tdt.example.com')
    await userEvent.type(screen.getByLabelText('API key'), 'nope')
    await userEvent.click(screen.getByRole('button', { name: 'Save connection' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('key must start with "tdt_"')
  })

  it('clears the typed key and leaves it out of the page and the mutation cache when adding fails', async () => {
    const { queryClient } = await openForm()
    failNext('POST', path, 400, 'invalid', 'url must start with http')
    await userEvent.type(screen.getByLabelText('Name'), 'tdt-bad')
    await userEvent.type(screen.getByLabelText('URL'), 'ftp://nope')
    await userEvent.type(screen.getByLabelText('API key'), newKey)
    await userEvent.click(screen.getByRole('button', { name: 'Save connection' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('url must start with http')
    expect(screen.getByLabelText('API key')).toHaveValue('')
    expect(document.body.textContent).not.toContain(newKey)
    expect(rememberedMutations(queryClient)).not.toContain(newKey)
  })

  it('clears a replaced key and leaves it out of the mutation cache when editing fails', async () => {
    const { queryClient } = await openList()
    await userEvent.click(screen.getByRole('button', { name: 'Edit tdt-prod' }))
    failNext('PUT', `${path}/1`, 409, 'conflict', 'This connection was changed by someone else since you opened it.')
    await userEvent.type(screen.getByLabelText('API key'), newKey)
    await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('changed by someone else')
    expect(screen.getByLabelText('API key')).toHaveValue('')
    expect(document.body.textContent).not.toContain(newKey)
    expect(rememberedMutations(queryClient)).not.toContain(newKey)
  })

  it.each(['abc', '1h', '0', '-5', '0.001'])('refuses "%s" minutes with a field error and sends nothing', async (minutes) => {
    await openForm()
    await userEvent.type(screen.getByLabelText('Name'), 'tdt-minutes')
    await userEvent.type(screen.getByLabelText('URL'), 'https://tdt.example.com')
    await userEvent.type(screen.getByLabelText('API key'), newKey)
    await userEvent.type(screen.getByLabelText('Apply timeout (minutes)'), minutes)
    await userEvent.click(screen.getByRole('button', { name: 'Save connection' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Apply timeout must be a number of minutes above 0')
    expect(screen.getByLabelText('Apply timeout (minutes)')).toHaveAttribute('aria-invalid', 'true')
    expect(lastRequest('POST', path)).toBeUndefined()
  })

  it('hints at the name rule and that a connection without labels is unusable', async () => {
    await openForm()
    expect(screen.getByText(/lower-case letters, digits and hyphens, at most 63/i)).toBeInTheDocument()
    expect(screen.getByText(/A connection with no labels cannot be used by any job/)).toBeInTheDocument()
  })

  it('edits a connection and sends an empty key so the stored key is kept', async () => {
    await openList()
    await userEvent.click(screen.getByRole('button', { name: 'Edit tdt-prod' }))
    expect(screen.getByLabelText('Name')).toHaveValue('tdt-prod')
    expect(screen.getByLabelText('Name')).toHaveAttribute('readonly')
    const key = screen.getByLabelText('API key')
    expect(key).toHaveValue('')
    expect(key).toHaveAttribute('placeholder', 'Leave empty to keep the stored key')
    await userEvent.clear(screen.getByLabelText('URL'))
    await userEvent.type(screen.getByLabelText('URL'), 'https://tdt2.example.com')
    await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Save changes' })).not.toBeInTheDocument())
    expect(lastRequest('PUT', `${path}/1`)?.body).toEqual({
      version: 1,
      url: 'https://tdt2.example.com',
      key: '',
      allowed_labels: ['prod', 'staging'],
      plan_timeout_seconds: 1800,
      approval_timeout_seconds: 86400,
      apply_timeout_seconds: 3600,
    })
  })

  it('sends a new key when one is typed on edit', async () => {
    await openList()
    await userEvent.click(screen.getByRole('button', { name: 'Edit tdt-lab' }))
    await userEvent.type(screen.getByLabelText('API key'), newKey)
    await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Save changes' })).not.toBeInTheDocument())
    expect(lastRequest('PUT', `${path}/2`)?.body).toMatchObject({ version: 1, key: newKey })
  })

  it('shows the version and workspace count when the test passes', async () => {
    await openList()
    await userEvent.click(screen.getByRole('button', { name: 'Test tdt-prod' }))
    expect(await screen.findByText('Version 2.4.1, 3 workspaces visible')).toBeInTheDocument()
    expect(lastRequest('POST', `${path}/1/test`)).toBeDefined()
  })

  it('shows the message when the test fails', async () => {
    await openList()
    await userEvent.click(screen.getByRole('button', { name: 'Test tdt-lab' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('TerraDuckTel could not be reached.')
  })

  it('shows the server message and keeps the row when the connection changed since it was listed', async () => {
    await openList()
    mockState().terraDuckTelConnections.find((connection) => connection.name === 'tdt-lab')!.version = 2
    await userEvent.click(screen.getByRole('button', { name: 'Delete tdt-lab' }))
    await userEvent.click(screen.getByRole('button', { name: 'Delete connection' }))
    expect(await screen.findByText(/changed by someone else/)).toBeInTheDocument()
    expect(screen.getByRole('row', { name: /tdt-lab/ })).toBeInTheDocument()
  })

  it('deletes a connection after confirmation, sending its version', async () => {
    await openList()
    await userEvent.click(screen.getByRole('button', { name: 'Delete tdt-lab' }))
    await userEvent.click(screen.getByRole('button', { name: 'Delete connection' }))
    await waitFor(() => expect(screen.queryByRole('row', { name: /tdt-lab/ })).not.toBeInTheDocument())
    const deletion = lastRequest('DELETE', `${path}/2`)
    expect(deletion?.search).toBe('?version=1')
  })
})
