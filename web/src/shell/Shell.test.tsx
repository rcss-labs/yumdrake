import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it, vi } from 'vitest'
import { App } from '../App'
import {
  accessManagerMe,
  adminMe,
  auditorMe,
  connectionsManagerMe,
  failNext,
  inventoryManagerMe,
  inventoryViewerMe,
  jobManagerMe,
  requests,
  secretsManagerMe,
  secretsViewerMe,
  server,
  viewerMe,
} from '../test/server'
import { ErrorBoundary } from './ErrorBoundary'
import { renderApp } from '../test/render'
import { setStatus } from '../features/assistant/assistantTestKit'

async function mainNav() {
  return within(await screen.findByRole('navigation', { name: 'Main' }))
}

describe('the application shell', () => {
  it('lists fourteen sections for an administrator', async () => {
    renderApp(<App />, { me: adminMe })
    const nav = await mainNav()
    // The label is the first span; Approvals may also carry a count badge once its request answers.
    expect(nav.getAllByRole('link').map((link) => link.querySelector('span')?.textContent)).toEqual([
      'Overview',
      'Step health',
      'Jobs',
      'Runs',
      'Queue',
      'Approvals',
      'Schedules',
      'Freezes',
      'Calendar',
      'Inventory',
      'Secrets',
      'CLI',
      'How-to',
      'Steps and blocks',
      'Admin',
    ])
  })

  it('lists eleven sections, without Inventory, Secrets or Admin, for a person with no grants', async () => {
    renderApp(<App />, { me: viewerMe })
    const nav = await mainNav()
    expect(nav.getAllByRole('link')).toHaveLength(11)
    expect(nav.queryByRole('link', { name: 'Inventory' })).not.toBeInTheDocument()
    expect(nav.queryByRole('link', { name: 'Secrets' })).not.toBeInTheDocument()
    expect(nav.queryByRole('link', { name: 'Admin' })).not.toBeInTheDocument()
  })

  it('hides Admin from a person who only manages jobs, as no Admin section is open to them', async () => {
    renderApp(<App />, { me: jobManagerMe })
    expect((await mainNav()).queryByRole('link', { name: 'Admin' })).not.toBeInTheDocument()
  })

  it.each([accessManagerMe, connectionsManagerMe, auditorMe])('shows Admin to $name', async (person) => {
    renderApp(<App />, { me: person })
    expect((await mainNav()).getByRole('link', { name: 'Admin' })).toBeInTheDocument()
  })

  it.each([secretsManagerMe, secretsViewerMe, inventoryViewerMe, inventoryManagerMe])('does not show Admin to $name: their grant opens no Admin tab', async (person) => {
    renderApp(<App />, { me: person })
    expect((await mainNav()).queryByRole('link', { name: 'Admin' })).not.toBeInTheDocument()
  })

  it.each(['/inventory', '/secrets'])('shows the no-access page on %s to a person with no grants', async (route) => {
    renderApp(<App />, { route, me: viewerMe })
    expect(await screen.findByText('You do not have access')).toBeInTheDocument()
  })

  it('opens /inventory for view_inventory and /secrets for view_secrets', async () => {
    const first = renderApp(<App />, { route: '/inventory', me: inventoryViewerMe })
    expect(await screen.findByRole('heading', { level: 1, name: 'Inventory' })).toBeInTheDocument()
    first.unmount()
    renderApp(<App />, { route: '/secrets', me: secretsViewerMe })
    expect(await screen.findByRole('heading', { level: 1, name: 'Secrets' })).toBeInTheDocument()
  })

  it('shows Inventory, then Secrets right below it, only with the grants', async () => {
    renderApp(<App />, { me: { ...inventoryViewerMe, grants: [...inventoryViewerMe.grants, ...secretsViewerMe.grants] } })
    const nav = await mainNav()
    const labels = nav.getAllByRole('link').map((link) => link.querySelector('span')?.textContent)
    expect(labels.slice(labels.indexOf('Inventory'), labels.indexOf('Inventory') + 2)).toEqual(['Inventory', 'Secrets'])
  })

  it('shows Inventory alone for view_inventory and Secrets alone for view_secrets', async () => {
    const first = renderApp(<App />, { me: inventoryManagerMe })
    let nav = await mainNav()
    expect(nav.getByRole('link', { name: 'Inventory' })).toBeInTheDocument()
    expect(nav.queryByRole('link', { name: 'Secrets' })).not.toBeInTheDocument()
    first.unmount()
    renderApp(<App />, { me: secretsManagerMe })
    nav = await mainNav()
    expect(nav.getByRole('link', { name: 'Secrets' })).toBeInTheDocument()
    expect(nav.queryByRole('link', { name: 'Inventory' })).not.toBeInTheDocument()
  })

  it('marks the current section and follows the route', async () => {
    renderApp(<App />, { route: '/jobs/3', me: inventoryViewerMe })
    const nav = await mainNav()
    expect(nav.getByRole('link', { name: 'Jobs' })).toHaveAttribute('aria-current', 'page')
    expect(nav.getByRole('link', { name: 'Overview' })).not.toHaveAttribute('aria-current')
    await userEvent.click(nav.getByRole('link', { name: 'Inventory' }))
    expect(nav.getByRole('link', { name: 'Inventory' })).toHaveAttribute('aria-current', 'page')
    expect(nav.getByRole('link', { name: 'Jobs' })).not.toHaveAttribute('aria-current')
  })

  it('marks Overview only on the home page', async () => {
    renderApp(<App />, { route: '/' })
    const nav = await mainNav()
    expect(nav.getByRole('link', { name: 'Overview' })).toHaveAttribute('aria-current', 'page')
    expect(screen.getByRole('heading', { level: 1, name: 'Overview' })).toBeInTheDocument()
  })

  it('marks How-to and Steps and blocks as current only on their own addresses', async () => {
    const guide = renderApp(<App />, { route: '/how-to/schedule-a-run' })
    let nav = await mainNav()
    expect(nav.getByRole('link', { name: 'How-to' })).toHaveAttribute('aria-current', 'page')
    expect(nav.getByRole('link', { name: 'Steps and blocks' })).not.toHaveAttribute('aria-current')
    guide.unmount()
    renderApp(<App />, { route: '/reference/run-job' })
    nav = await mainNav()
    expect(nav.getByRole('link', { name: 'Steps and blocks' })).toHaveAttribute('aria-current', 'page')
    expect(nav.getByRole('link', { name: 'How-to' })).not.toHaveAttribute('aria-current')
  })

  it('shows How-to and Steps and blocks to every signed-in person, right after CLI', async () => {
    renderApp(<App />, { me: viewerMe })
    const nav = await mainNav()
    const labels = nav.getAllByRole('link').map((link) => link.querySelector('span')?.textContent)
    expect(labels.slice(-3)).toEqual(['CLI', 'How-to', 'Steps and blocks'])
  })

  it('has one main landmark and a labelled navigation', async () => {
    renderApp(<App />)
    await mainNav()
    expect(screen.getAllByRole('main')).toHaveLength(1)
    expect(screen.getAllByRole('navigation', { name: 'Main' })).toHaveLength(1)
  })

  it('docks the assistant panel beside the page once the person opens it, and not before', async () => {
    setStatus()
    renderApp(<App />)
    await mainNav()
    expect(screen.queryByRole('complementary', { name: 'Assistant' })).not.toBeInTheDocument()
    await userEvent.click(await screen.findByRole('button', { name: /Ask Yumdrake/ }))
    expect(await screen.findByRole('complementary', { name: 'Assistant' })).toBeInTheDocument()
    expect(screen.getAllByRole('main')).toHaveLength(1)
  })

  it('shows who is signed in and signs out', async () => {
    renderApp(<App />, { me: viewerMe })
    expect(await screen.findByText(viewerMe.name)).toBeInTheDocument()
    expect(screen.getByText(viewerMe.email)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Sign out' }))
    expect(await screen.findByRole('button', { name: 'Sign in' })).toBeInTheDocument()
  })

  it('says so in plain words when sign-out could not reach the server', async () => {
    renderApp(<App />)
    const button = await screen.findByRole('button', { name: 'Sign out' })
    failNext('POST', '/api/v1/auth/logout', 500, 'internal', 'The server had a problem.')
    await userEvent.click(button)
    expect(await screen.findByRole('alert')).toHaveTextContent(/could not sign you out/i)
    expect(screen.getByRole('button', { name: 'Sign out' })).toBeInTheDocument()
  })

  it('shows a page not found message with a link to Jobs for an unknown path', async () => {
    renderApp(<App />, { route: '/nowhere' })
    expect(await screen.findByRole('heading', { name: 'Page not found' })).toBeInTheDocument()
    const main = within(screen.getByRole('main'))
    expect(main.getByRole('link', { name: 'Go to Jobs' })).toHaveAttribute('href', '/jobs')
  })

  it('does not flash page not found when a signed-in person opens the sign-in address', async () => {
    const { location } = renderApp(<App />, { route: '/sign-in' })
    expect(await screen.findByRole('navigation', { name: 'Main' })).toBeInTheDocument()
    expect(screen.queryByText('Page not found')).not.toBeInTheDocument()
    expect(location().pathname).toBe('/')
  })

  it('sends an old /versions link to the Overview', async () => {
    const { location } = renderApp(<App />, { route: '/versions' })
    expect(await screen.findByRole('heading', { level: 1, name: 'Overview' })).toBeInTheDocument()
    expect(location().pathname).toBe('/')
  })

  it('shows no access, and asks the admin endpoints for nothing, to a non-admin on an admin address', async () => {
    renderApp(<App />, { route: '/admin/users', me: viewerMe })
    expect(await screen.findByText('You do not have access')).toBeInTheDocument()
    expect(requests.filter((request) => request.path.startsWith('/api/v1/admin/'))).toEqual([])
  })
})

describe('lists the server sends as null', () => {
  it('renders the app for a person whose grants are null', async () => {
    server.use(http.get('/api/v1/me', () => HttpResponse.json({ ...viewerMe, grants: null })))
    renderApp(<App />)
    const nav = await mainNav()
    expect(nav.getAllByRole('link')).toHaveLength(11)
  })
})

describe('the error boundary', () => {
  function Broken(): never {
    throw new Error('boom')
  }

  it('shows a readable message with a reload button instead of a blank page', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => undefined)
    renderApp(
      <ErrorBoundary>
        <Broken />
      </ErrorBoundary>,
    )
    expect(await screen.findByRole('alert')).toHaveTextContent('Something went wrong')
    expect(screen.getByRole('button', { name: 'Reload the page' })).toBeInTheDocument()
    consoleError.mockRestore()
  })
})
