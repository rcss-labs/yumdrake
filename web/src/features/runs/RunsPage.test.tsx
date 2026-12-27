import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { failNext, mockState, requests } from '../../test/server'
import { renderApp } from '../../test/render'
import { RunsPage } from './RunsPage'

const runLinks = () => screen.queryAllByRole('link', { name: /^#\d+$/ }).map((link) => link.textContent)
const listRequests = () => requests.filter((request) => request.method === 'GET' && request.path === '/api/v1/runs')
const lastSearch = () => new URLSearchParams(listRequests().at(-1)?.search ?? '')

function addRuns(count: number) {
  const template = mockState().runs.find((run) => run.id === 109)!
  for (let index = 0; index < count; index += 1) {
    mockState().runs.push({ ...template, id: 200 + index })
  }
}

describe('the Runs page', () => {
  it('lists every run, newest first', async () => {
    renderApp(<RunsPage />, { route: '/runs' })
    expect(await screen.findByRole('heading', { level: 1, name: 'Runs' })).toBeInTheDocument()
    await screen.findByRole('link', { name: '#109' })
    expect(runLinks()).toEqual(['#109', '#108', '#107', '#106', '#105', '#104', '#103', '#102', '#101'])
    expect(screen.getByRole('columnheader', { name: 'Job' })).toBeInTheDocument()
  })

  const bar = () => within(screen.getByRole('group', { name: 'Filter and sort' }))
  const header = (name: string) => within(screen.getByRole('table', { name: 'Runs' })).getByRole('button', { name })
  async function choose(filter: string, option: string | RegExp) {
    await userEvent.click(bar().getByRole('button', { name: new RegExp(`^${filter}`) }))
    await userEvent.click(within(screen.getByRole('dialog', { name: filter })).getByRole('checkbox', { name: option }))
    await userEvent.keyboard('{Escape}')
  }

  it('filters by status: the choices send their states and are kept in the URL', async () => {
    const view = renderApp(<RunsPage />, { route: '/runs' })
    await screen.findByRole('link', { name: '#109' })
    await choose('Status', 'Failed')
    await waitFor(() => expect(runLinks()).toEqual(['#106', '#105']))
    expect(lastSearch().getAll('state')).toEqual(['failed', 'partially_succeeded', 'needs_reconciliation'])
    expect(view.location().search).toBe('?status=failed')
    expect(screen.getByRole('status')).toHaveTextContent('2 runs')
    await choose('Status', 'Waiting')
    await waitFor(() => expect(runLinks()).toEqual(['#106', '#105', '#103', '#102', '#101']))
    expect(lastSearch().getAll('state')).toEqual(['failed', 'partially_succeeded', 'needs_reconciliation', 'planned', 'waiting_approval', 'resolving'])
    await userEvent.click(screen.getByRole('button', { name: 'Reset' }))
    await choose('Status', 'Cancelled or stopped')
    await waitFor(() => expect(runLinks()).toEqual(['#107']))
    expect(lastSearch().getAll('state')).toEqual(['cancelled', 'rejected', 'expired', 'invalidated'])
    expect(view.location().search).toBe('?status=stopped')
  })

  it('filters by environment, label, job and who started the run, from the choices the server lists', async () => {
    const view = renderApp(<RunsPage />, { route: '/runs' })
    await screen.findByRole('link', { name: '#109' })
    await choose('Environment', 'preprod-01')
    await waitFor(() => expect(runLinks()).toEqual(['#106', '#101']))
    expect(lastSearch().getAll('environment')).toEqual(['preprod-01'])
    expect(view.location().search).toBe('?environment=preprod-01')
    await userEvent.click(screen.getByRole('button', { name: 'Reset' }))
    await choose('Label', 'dev')
    await waitFor(() => expect(lastSearch().getAll('label')).toEqual(['dev']))
    await userEvent.click(screen.getByRole('button', { name: 'Reset' }))
    await choose('Job', 'Billing service only')
    await waitFor(() => expect(runLinks()).toEqual(['#107', '#102']))
    expect(lastSearch().getAll('job')).toEqual(['2'])
    expect(view.location().search).toBe('?job=2')
    await userEvent.click(screen.getByRole('button', { name: 'Reset' }))
    await choose('Started by', 'Omer Katz')
    await waitFor(() => expect(runLinks()).toEqual(['#107', '#104', '#102']))
    expect(lastSearch().getAll('by')).toEqual(['3'])
    expect(view.location().search).toBe('?by=3')
  })

  it('starts from the filters in the address', async () => {
    renderApp(<RunsPage />, { route: '/runs?status=succeeded&environment=hetzner-01&q=deploy&job=1' })
    await screen.findByRole('link', { name: '#109' })
    expect(runLinks()).toEqual(['#109', '#108'])
    expect(lastSearch().getAll('job')).toEqual(['1'])
    expect(bar().getByRole('button', { name: 'Status Succeeded' })).toBeInTheDocument()
    expect(bar().getByRole('button', { name: 'Environment hetzner-01' })).toBeInTheDocument()
    expect(screen.getByRole('searchbox', { name: 'Job, label, environment, manifest or run id' })).toHaveValue('deploy')
  })

  it('says so when no run matches the filters', async () => {
    renderApp(<RunsPage />, { route: '/runs' })
    await screen.findByRole('link', { name: '#109' })
    await userEvent.type(screen.getByRole('searchbox', { name: 'Job, label, environment, manifest or run id' }), 'nobody-here')
    expect(await screen.findByText('No runs match these filters')).toBeInTheDocument()
    expect(bar().getByRole('button', { name: 'Reset' })).toBeInTheDocument()
  })

  it('sorts from a column header and the Sort menu, always sending the direction', async () => {
    const view = renderApp(<RunsPage />, { route: '/runs' })
    await screen.findByRole('link', { name: '#109' })
    expect(lastSearch().get('sort')).toBe('started')
    expect(lastSearch().get('dir')).toBe('desc')
    await userEvent.click(header('Environment'))
    await waitFor(() => expect(lastSearch().get('sort')).toBe('environment'))
    expect(lastSearch().get('dir')).toBe('asc')
    await waitFor(() => expect(runLinks().slice(0, 2)).toEqual(['#109', '#108']))
    expect(view.location().search).toBe('?sort=environment&dir=asc')
    await userEvent.click(header('Environment'))
    await waitFor(() => expect(lastSearch().get('dir')).toBe('desc'))
    await userEvent.click(bar().getByRole('button', { name: /^Sort:/ }))
    await userEvent.click(screen.getByRole('radio', { name: 'Started by' }))
    await waitFor(() => expect(lastSearch().get('sort')).toBe('by'))
    expect(lastSearch().get('dir')).toBe('asc')
    await userEvent.keyboard('{Escape}')
    await userEvent.click(header('Started'))
    await waitFor(() => expect(lastSearch().get('sort')).toBe('started'))
    expect(lastSearch().get('dir')).toBe('desc')
  })

  it('says so when nothing has run yet', async () => {
    mockState().runs = []
    renderApp(<RunsPage />, { route: '/runs' })
    expect(await screen.findByText('No runs yet')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Load older' })).not.toBeInTheDocument()
  })

  it('pages back with "Load older" using before, then stops offering it', async () => {
    addRuns(55)
    renderApp(<RunsPage />, { route: '/runs' })
    await screen.findByRole('link', { name: '#254' })
    expect(runLinks()).toHaveLength(50)
    await userEvent.click(screen.getByRole('button', { name: 'Load older' }))
    await waitFor(() => expect(runLinks()).toHaveLength(64))
    const older = listRequests().find((request) => new URLSearchParams(request.search).has('before'))
    expect(new URLSearchParams(older?.search).get('before')).toBe('205')
    expect(runLinks()[0]).toBe('#254')
    expect(runLinks()[50]).toBe('#204')
    expect(runLinks()[55]).toBe('#109')
    expect(screen.queryByRole('button', { name: 'Load older' })).not.toBeInTheDocument()
  })

  it('pages with offset in any other order, and starts again when the order changes', async () => {
    addRuns(55)
    renderApp(<RunsPage />, { route: '/runs?sort=run&dir=asc' })
    await screen.findByRole('link', { name: '#101' })
    expect(runLinks()).toHaveLength(50)
    await userEvent.click(screen.getByRole('button', { name: 'Load more' }))
    await waitFor(() => expect(runLinks()).toHaveLength(64))
    const next = listRequests().find((request) => new URLSearchParams(request.search).has('offset'))
    expect(new URLSearchParams(next?.search).get('offset')).toBe('50')
    expect(new URLSearchParams(next?.search).has('before')).toBe(false)
    expect(runLinks()[63]).toBe('#254')
    expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument()
    await userEvent.click(header('Run'))
    await waitFor(() => expect(runLinks()).toHaveLength(50))
    expect(runLinks()[0]).toBe('#254')
  })

  it('starts again from the newest page when a filter changes', async () => {
    addRuns(55)
    renderApp(<RunsPage />, { route: '/runs' })
    await screen.findByRole('link', { name: '#254' })
    await userEvent.click(screen.getByRole('button', { name: 'Load older' }))
    await waitFor(() => expect(runLinks()).toHaveLength(64))
    await choose('Status', 'Succeeded')
    // 57 runs succeeded: only the newest page of them is shown, with Load older offered again.
    await waitFor(() => expect(runLinks()).toHaveLength(50))
    expect(screen.getByRole('button', { name: 'Load older' })).toBeInTheDocument()
    expect(listRequests().filter((request) => new URLSearchParams(request.search).has('before'))).toHaveLength(1)
  })

  it('loses and repeats no run when the first page is refreshed after new runs arrived', async () => {
    addRuns(55)
    const view = renderApp(<RunsPage />, { route: '/runs' })
    await screen.findByRole('link', { name: '#254' })
    await userEvent.click(screen.getByRole('button', { name: 'Load older' }))
    await waitFor(() => expect(runLinks()).toHaveLength(64))
    const template = mockState().runs.find((run) => run.id === 109)!
    for (let id = 300; id < 305; id += 1) mockState().runs.push({ ...template, id })
    await view.queryClient.invalidateQueries({ queryKey: ['runs'] })
    await waitFor(() => expect(runLinks()).toHaveLength(69))
    const expected = [...mockState().runs.map((run) => run.id)].sort((a, b) => b - a).map((id) => `#${id}`)
    expect(runLinks()).toEqual(expected)
  })

  it('keeps the loaded runs and says so when an older page fails', async () => {
    addRuns(55)
    renderApp(<RunsPage />, { route: '/runs' })
    await screen.findByRole('link', { name: '#254' })
    failNext('GET', '/api/v1/runs', 500, 'internal', 'Boom')
    await userEvent.click(screen.getByRole('button', { name: 'Load older' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Older runs could not be loaded')
    expect(runLinks()).toHaveLength(50)
    await userEvent.click(screen.getByRole('button', { name: 'Load older' }))
    await waitFor(() => expect(runLinks()).toHaveLength(64))
  })

  it('waits for a pause in typing before searching, while the address follows every key', async () => {
    const view = renderApp(<RunsPage />, { route: '/runs' })
    await screen.findByRole('link', { name: '#109' })
    await userEvent.type(screen.getByRole('searchbox', { name: 'Job, label, environment, manifest or run id' }), 'portal')
    expect(view.location().search).toBe('?q=portal')
    await waitFor(() => expect(runLinks()).toEqual(['#106', '#105', '#104', '#101']))
    const asked = listRequests().map((request) => new URLSearchParams(request.search).get('q'))
    expect(asked.filter((q) => q !== null)).toEqual(['portal'])
    expect(lastSearch().get('q')).toBe('portal')
  })

  it('asks the server for the total, which the filter bar shows', async () => {
    renderApp(<RunsPage />, { route: '/runs' })
    await screen.findByRole('link', { name: '#109' })
    expect(lastSearch().get('total')).toBe('1')
    expect(screen.getByRole('status')).toHaveTextContent('9 runs')
  })

  it('keeps the search box, and its focus, while a search that matched nothing is cleared', async () => {
    renderApp(<RunsPage />, { route: '/runs' })
    await screen.findByRole('link', { name: '#109' })
    const box = screen.getByRole('searchbox', { name: 'Job, label, environment, manifest or run id' })
    await userEvent.type(box, 'nobody-here')
    expect(await screen.findByText('No runs match these filters')).toBeInTheDocument()
    await userEvent.clear(box)
    expect(box).toBeInTheDocument()
    expect(box).toHaveFocus()
    expect(await screen.findByRole('link', { name: '#109' })).toBeInTheDocument()
    expect(box).toBeInTheDocument()
  })

  it('shows a run once when a run that arrived meanwhile shifts an offset page', async () => {
    addRuns(55)
    renderApp(<RunsPage />, { route: '/runs?sort=run&dir=asc' })
    await screen.findByRole('link', { name: '#101' })
    expect(runLinks()).toHaveLength(50)
    // A run older than every other one pushes the last row of the first page onto the second.
    const template = mockState().runs.find((run) => run.id === 109)!
    mockState().runs.push({ ...template, id: 50 })
    await userEvent.click(screen.getByRole('button', { name: 'Load more' }))
    await waitFor(() => expect(runLinks().length).toBeGreaterThan(50))
    expect(new Set(runLinks()).size).toBe(runLinks().length)
    expect(runLinks()).toHaveLength(64)
  })

  it('shows an error with a retry when the list cannot be loaded', async () => {
    failNext('GET', '/api/v1/runs', 500, 'internal')
    renderApp(<RunsPage />, { route: '/runs' })
    const alert = await screen.findByRole('alert')
    await userEvent.click(within(alert).getByRole('button', { name: /try again|retry/i }))
    expect(await screen.findByRole('link', { name: '#109' })).toBeInTheDocument()
  })
})
