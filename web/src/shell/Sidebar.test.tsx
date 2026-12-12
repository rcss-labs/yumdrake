import { act, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { App } from '../App'
import { renderApp } from '../test/render'
import { adminMe, jobManagerMe, mockState, requests, viewerMe } from '../test/server'

afterEach(() => vi.useRealTimers())

async function approvalsLink() {
  const nav = await screen.findByRole('navigation', { name: 'Main' })
  return nav.querySelector<HTMLAnchorElement>('a[href="/approvals"]') as HTMLAnchorElement
}

describe('the approvals count in the sidebar', () => {
  it('shows how many waiting runs the person may approve', async () => {
    renderApp(<App />, { me: adminMe })
    await waitFor(async () => expect((await approvalsLink()).textContent).toBe('Approvals1'))
    expect(await approvalsLink()).toHaveAccessibleName('Approvals, 1 waiting')
  })

  it('does not count runs the person may not approve', async () => {
    renderApp(<App />, { me: jobManagerMe })
    await approvalsLink()
    await waitFor(() => expect(requests.some((request) => request.path === '/api/v1/approvals')).toBe(true))
    await new Promise((resolve) => setTimeout(resolve, 30))
    expect((await approvalsLink()).textContent).toBe('Approvals')
  })

  it('shows no count when nothing is waiting', async () => {
    const run = mockState().runs.find((candidate) => candidate.id === 103)
    if (run) run.state = 'queued'
    renderApp(<App />, { me: viewerMe })
    await approvalsLink()
    await waitFor(() => expect(requests.some((request) => request.path === '/api/v1/approvals')).toBe(true))
    await new Promise((resolve) => setTimeout(resolve, 30))
    expect((await approvalsLink()).textContent).toBe('Approvals')
  })

  it('asks again every 30 seconds', async () => {
    // Timers are faked before the page renders, so the query's interval is the fake one.
    vi.useFakeTimers({ shouldAdvanceTime: true })
    renderApp(<App />, { me: adminMe })
    await waitFor(async () => expect((await approvalsLink()).textContent).toBe('Approvals1'))
    const run = mockState().runs.find((candidate) => candidate.id === 103)
    if (run) run.state = 'queued'
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000)
    })
    await waitFor(async () => expect((await approvalsLink()).textContent).toBe('Approvals'))
  })
})

describe('the profile link in the sidebar', () => {
  it('links the name and email block to the profile page', async () => {
    renderApp(<App />, { me: adminMe })
    const link = await screen.findByRole('link', { name: 'Your profile' })
    expect(link).toHaveAttribute('href', '/profile')
    expect(link).toHaveTextContent(adminMe.name)
    expect(link).toHaveTextContent(adminMe.email)
  })
})

describe('the Queue item in the sidebar', () => {
  it('sits right under Runs', async () => {
    renderApp(<App />, { me: viewerMe })
    const nav = await screen.findByRole('navigation', { name: 'Main' })
    const links = Array.from(nav.querySelectorAll('a')).map((link) => link.getAttribute('href'))
    expect(links.indexOf('/queue')).toBe(links.indexOf('/runs') + 1)
  })
})

describe('the calendar link in the sidebar', () => {
  it('sits after Freezes and opens the calendar', async () => {
    renderApp(<App />, { me: viewerMe })
    const nav = await screen.findByRole('navigation', { name: 'Main' })
    const links = Array.from(nav.querySelectorAll('a')).map((link) => link.getAttribute('href'))
    expect(links.indexOf('/calendar')).toBe(links.indexOf('/freezes') + 1)
    expect(nav.querySelector('a[href="/calendar"]')).toHaveAccessibleName('Calendar')
  })
})

describe('the Ask Yumdrake button in the sidebar', () => {
  it('is not drawn without the assistant', async () => {
    renderApp(<App />, { me: adminMe })
    await screen.findByRole('navigation', { name: 'Main' })
    expect(screen.queryByRole('button', { name: /Ask Yumdrake/ })).toBeNull()
  })
})
