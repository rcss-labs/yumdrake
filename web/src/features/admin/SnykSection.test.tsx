import type { QueryClient } from '@tanstack/react-query'
import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { chooseOption, selectedValue } from '../../test/select'
import { connectionsManagerMe, failNext, mockState, requests, snykConnectionFixture } from '../../test/server'

const route = '/admin/snyk'
const path = '/api/v1/admin/snyk-connection'
const newToken = 'snyk-secret-token-9Z'
const newOrgId = '5b1d2c3e-4f50-4a61-8b72-93a4b5c6d7e8'
const otherOrgId = '9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d'
const badOrgId = 'bad00000-0000-4000-8000-000000000000'

async function openSection(configured: boolean) {
  if (configured) {
    mockState().snykConnection = structuredClone(snykConnectionFixture)
  }
  const rendered = renderApp(<App />, { route, me: connectionsManagerMe })
  await screen.findByLabelText('Organization ID')
  return rendered
}

/** Every mutation the query client still remembers, with its variables and data, as one string. */
function rememberedMutations(queryClient: QueryClient) {
  return JSON.stringify(queryClient.getMutationCache().getAll().map((mutation) => [mutation.state.variables, mutation.state.data]))
}

function lastRequest(method: string) {
  const matching = requests.filter((request) => request.method === method && request.path === path)
  return matching[matching.length - 1]
}

describe('the Snyk section', () => {
  it('shows an empty form with the three regions when nothing is configured', async () => {
    await openSection(false)
    expect(screen.getByText(/No Snyk connection yet/)).toBeInTheDocument()
    expect(screen.getByLabelText('Region')).toBeInTheDocument()
    expect(screen.getByLabelText('Organization ID')).toHaveValue('')
    expect(screen.queryByRole('button', { name: 'Remove' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Test' })).not.toBeInTheDocument()
  })

  it('creates the connection with version 0 and keeps the token out of the page and the mutation cache', async () => {
    const { queryClient } = await openSection(false)
    await userEvent.type(screen.getByLabelText('Organization ID'), newOrgId)
    const token = screen.getByLabelText('API token')
    expect(token).toHaveAttribute('type', 'password')
    expect(token).toHaveAttribute('autocomplete', 'off')
    await userEvent.type(token, newToken)
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(lastRequest('PUT')?.body).toEqual({ version: 0, region: 'us', org_id: newOrgId, token: newToken }))
    expect(await screen.findByText(`…${newToken.slice(-4)}`)).toBeInTheDocument()
    expect(screen.getByLabelText('API token')).toHaveValue('')
    expect(document.body.textContent).not.toContain(newToken)
    expect(rememberedMutations(queryClient)).not.toContain(newToken)
  })

  it('sends the region in lower case when EU is picked on create', async () => {
    await openSection(false)
    await chooseOption(userEvent, screen.getByLabelText('Region'), 'eu')
    await userEvent.type(screen.getByLabelText('Organization ID'), newOrgId)
    await userEvent.type(screen.getByLabelText('API token'), newToken)
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(lastRequest('PUT')?.body).toEqual({ version: 0, region: 'eu', org_id: newOrgId, token: newToken }))
  })

  it('refuses an organization ID that is not a UUID, as the server does', async () => {
    await openSection(false)
    await userEvent.type(screen.getByLabelText('Organization ID'), 'org-123')
    await userEvent.type(screen.getByLabelText('API token'), newToken)
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('must be a UUID')
  })

  it('shows the stored region and organization, and only the hint of the token', async () => {
    await openSection(true)
    expect(screen.getByLabelText('Organization ID')).toHaveValue(snykConnectionFixture.org_id)
    expect(selectedValue(screen.getByLabelText('Region'))).toBe('eu')
    const token = screen.getByLabelText('API token')
    expect(token).toHaveValue('')
    expect(token).toHaveAttribute('placeholder', 'Leave empty to keep the stored token')
    expect(screen.getByText('…k3Zq')).toBeInTheDocument()
  })

  it('saves a changed organization with the stored version and an empty token', async () => {
    await openSection(true)
    await userEvent.clear(screen.getByLabelText('Organization ID'))
    await userEvent.type(screen.getByLabelText('Organization ID'), otherOrgId)
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(lastRequest('PUT')?.body).toEqual({ version: 1, region: 'eu', org_id: otherOrgId, token: '' }))
  })

  it('shows the server message when the region changes without the token', async () => {
    await openSection(true)
    await chooseOption(userEvent, screen.getByLabelText('Region'), 'au')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('changing the region needs the token again')
  })

  it('clears a typed token and keeps it out of the page when saving fails', async () => {
    const { queryClient } = await openSection(true)
    failNext('PUT', path, 400, 'invalid', 'Snyk refused the token')
    await userEvent.type(screen.getByLabelText('API token'), newToken)
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Snyk refused the token')
    expect(screen.getByLabelText('API token')).toHaveValue('')
    expect(document.body.textContent).not.toContain(newToken)
    expect(rememberedMutations(queryClient)).not.toContain(newToken)
  })

  it('shows the stale message after someone else changed the connection', async () => {
    await openSection(true)
    const stored = mockState().snykConnection
    if (stored.configured) stored.version = 2
    await userEvent.clear(screen.getByLabelText('Organization ID'))
    await userEvent.type(screen.getByLabelText('Organization ID'), otherOrgId)
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('changed by someone else')
    // The page read the new version again, so the next save can go through.
    await waitFor(() => expect(requests.filter((request) => request.method === 'GET' && request.path === path).length).toBeGreaterThan(1))
    expect(screen.getByRole('alert')).toHaveTextContent('changed by someone else')
  })

  it('shows the stale message when the connection was removed meanwhile', async () => {
    await openSection(true)
    mockState().snykConnection = { configured: false }
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('changed by someone else')
  })

  it('does not show a token hint line value when the hint is empty', async () => {
    mockState().snykConnection = { ...snykConnectionFixture, token_hint: '' }
    renderApp(<App />, { route, me: connectionsManagerMe })
    await screen.findByLabelText('Organization ID')
    expect(screen.queryByText(/Stored token/)).not.toBeInTheDocument()
  })

  it('clears the test result after a save', async () => {
    await openSection(true)
    await userEvent.click(screen.getByRole('button', { name: 'Test' }))
    expect(await screen.findByText(/Connected to Example Org/)).toBeInTheDocument()
    await userEvent.clear(screen.getByLabelText('Organization ID'))
    await userEvent.type(screen.getByLabelText('Organization ID'), otherOrgId)
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(lastRequest('PUT')?.body).toMatchObject({ org_id: otherOrgId }))
    await waitFor(() => expect(screen.queryByText(/Connected to Example Org/)).not.toBeInTheDocument())
  })

  it('tests the stored token and shows the organization name', async () => {
    await openSection(true)
    await userEvent.click(screen.getByRole('button', { name: 'Test' }))
    expect(await screen.findByText(/Connected to Example Org/)).toBeInTheDocument()
  })

  it('shows the message when the test fails', async () => {
    await openSection(true)
    mockState().snykConnection = { ...snykConnectionFixture, org_id: badOrgId }
    await userEvent.click(screen.getByRole('button', { name: 'Test' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Snyk refused the token.')
  })

  it('removes the connection after confirmation, sending the version', async () => {
    await openSection(true)
    await userEvent.click(screen.getByRole('button', { name: 'Remove' }))
    await userEvent.click(screen.getByRole('button', { name: 'Remove connection' }))
    await waitFor(() => expect(requests.some((request) => request.method === 'DELETE' && request.path === path && request.search === '?version=1')).toBe(true))
    expect(await screen.findByText(/No Snyk connection yet/)).toBeInTheDocument()
  })
})
