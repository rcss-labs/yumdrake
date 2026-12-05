import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useNavigate } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { App } from '../../App'
import { groups, guides } from '../../docs/catalog'
import { renderApp } from '../../test/render'
import { HowToPage } from './HowToPage'

beforeEach(() => {
  // Recently added is relative to today: pin the clock (only Date, so timers and requests keep working).
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date('2026-12-05T10:00:00'))
})
afterEach(() => {
  vi.useRealTimers()
})

function groupCard(name: string) {
  return within(screen.getByRole('region', { name }))
}

function Back() {
  const navigate = useNavigate()
  return <button onClick={() => void navigate(-1)}>Back</button>
}

describe('the how-to home', () => {
  it('replaces the history entry while typing, so Back leaves the screen instead of undoing letters', async () => {
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    render(
      <MemoryRouter initialEntries={['/elsewhere', '/how-to']} initialIndex={1}>
        <Back />
        <Routes>
          <Route path="/how-to" element={<HowToPage />} />
          <Route path="/elsewhere" element={<p>elsewhere</p>} />
        </Routes>
      </MemoryRouter>,
    )
    await user.type(screen.getByRole('searchbox'), 'res')
    expect(screen.getByRole('searchbox')).toHaveValue('res')
    await user.click(screen.getByRole('button', { name: 'Back' }))
    expect(screen.getByText('elsewhere')).toBeInTheDocument()
  })

  it('asks what the person wants to do and shows every guide under its group', async () => {
    renderApp(<App />, { route: '/how-to' })
    expect(await screen.findByRole('heading', { level: 1, name: 'What do you want to do?' })).toBeInTheDocument()
    for (const group of groups) {
      expect(groupCard(group.name).getByText(group.hint)).toBeInTheDocument()
    }
    expect(groupCard('Deploy').getByRole('link', { name: /Deploy a Lambda function/ })).toHaveAttribute('href', '/how-to/deploy-a-lambda-function')
    const inGroups = groups.reduce((count, group) => count + groupCard(group.name).getAllByRole('link').length, 0)
    expect(inGroups).toBe(guides.length)
  })

  it('lists the guides that count as new, newest first, at most eight, with the New tag', async () => {
    renderApp(<App />, { route: '/how-to' })
    const recent = within(await screen.findByRole('region', { name: 'Recently added' }))
    const links = recent.getAllByRole('link')
    expect(links).toHaveLength(8)
    expect(links[0]).toHaveTextContent('Build a release from several jobs')
    expect(recent.getAllByText('New')).toHaveLength(8)
  })

  it('never tags a guide added before the first new date', async () => {
    renderApp(<App />, { route: '/how-to' })
    await screen.findByRole('heading', { level: 1, name: 'What do you want to do?' })
    const secrets = groupCard('Control who and when').getByRole('link', { name: /^Manage secrets/ })
    expect(secrets).not.toHaveTextContent('New')
    expect(groupCard('Start here').getByRole('link', { name: /^Write the YAML files/ })).not.toHaveTextContent('New')
  })

  it('shows no New tag or Recently added row once the guides are older than 30 days', async () => {
    vi.setSystemTime(new Date('2027-06-01T10:00:00'))
    renderApp(<App />, { route: '/how-to' })
    await screen.findByRole('heading', { level: 1, name: 'What do you want to do?' })
    expect(screen.queryByRole('region', { name: 'Recently added' })).not.toBeInTheDocument()
    expect(screen.queryByText('New')).not.toBeInTheDocument()
  })

  it('narrows to one group with a toggle chip and keeps it in the address', async () => {
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    const { location } = renderApp(<App />, { route: '/how-to' })
    const chips = within(await screen.findByRole('group', { name: 'Show guides of' }))
    expect(chips.getAllByRole('button')).toHaveLength(groups.length + 1)
    expect(chips.getByRole('button', { name: 'Everything' })).toHaveAttribute('aria-pressed', 'true')
    await user.click(chips.getByRole('button', { name: 'Deploy' }))
    expect(chips.getByRole('button', { name: 'Deploy' })).toHaveAttribute('aria-pressed', 'true')
    expect(chips.getByRole('button', { name: 'Everything' })).toHaveAttribute('aria-pressed', 'false')
    expect(location().search).toBe('?group=deploy')
    expect(screen.queryByRole('region', { name: 'Set up' })).not.toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'Recently added' })).not.toBeInTheDocument()
    await user.click(chips.getByRole('button', { name: 'Everything' }))
    expect(screen.getByRole('region', { name: 'Set up' })).toBeInTheDocument()
  })

  it('searches guides, steps and blocks as you type, and keeps the search in the address', async () => {
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    const { location } = renderApp(<App />, { route: '/how-to' })
    await user.type(await screen.findByRole('searchbox', { name: /Search guides, steps and blocks/ }), 'restore')
    expect(location().search).toBe('?q=restore')
    expect(screen.getByRole('status')).toHaveTextContent(/\d+ guides? and \d+ (step or block|steps and blocks) match "restore"/)
    expect(groupCard('When a run goes wrong').getByRole('link', { name: /Restore a previous version/ })).toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'Set up' })).not.toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'Recently added' })).not.toBeInTheDocument()
  })

  it('offers matching steps and blocks, each linking to its entry on the reference screen', async () => {
    renderApp(<App />, { route: '/how-to?q=run-job' })
    const steps = within(await screen.findByRole('region', { name: 'Steps and blocks' }))
    expect(steps.getByRole('link', { name: 'run-job' })).toHaveAttribute('href', '/reference/run-job')
  })

  it('shows an empty state with a way to clear the search when nothing matches', async () => {
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    const { location } = renderApp(<App />, { route: '/how-to?q=zzzzqqqq' })
    expect(await screen.findByText(/Nothing matches/)).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Clear the search' }))
    expect(location().search).toBe('')
    expect(screen.getByRole('region', { name: 'Set up' })).toBeInTheDocument()
  })

  it.each(['.*', '(', '[a', '\\'])('treats %j as text: no error and no pattern', async (text) => {
    renderApp(<App />, { route: `/how-to?q=${encodeURIComponent(text)}` })
    expect(await screen.findByRole('heading', { level: 1, name: 'What do you want to do?' })).toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent(/match/)
  })

  it('focuses the search box on / unless a field has focus', async () => {
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    renderApp(<App />, { route: '/how-to' })
    const box = await screen.findByRole('searchbox', { name: /Search guides, steps and blocks/ })
    expect(box).not.toHaveFocus()
    await user.keyboard('/')
    expect(box).toHaveFocus()
    expect(box).toHaveValue('')
    await user.keyboard('a/')
    expect(box).toHaveValue('a/')
  })

  it('sends the old one-document address with a heading to the same heading of the YAML guide', async () => {
    const { location } = renderApp(<App />, { route: '/how-to#jobs' })
    await screen.findByRole('heading', { level: 1, name: 'Write the YAML files' })
    expect(location().pathname).toBe('/how-to/write-the-yaml-files')
    expect(location().hash).toBe('#jobs')
  })
})
