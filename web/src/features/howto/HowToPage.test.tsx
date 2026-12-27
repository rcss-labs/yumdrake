import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useNavigate } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { App } from '../../App'
import { groups, guides } from '../../docs/catalog'
import { guideDocs } from '../../docs/documents'
import { searchGuides, searchReference } from '../../docs/search'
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
  it('sorts the guides inside each group and filters them by when they were added, keeping every group', async () => {
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    renderApp(<App />, { route: '/how-to' })
    await screen.findByRole('heading', { level: 1, name: 'What do you want to do?' })
    const start = guideDocs.filter((guide) => guide.group === 'start')
    const titles = () => within(screen.getByRole('region', { name: 'Start here' })).getAllByRole('link').map((link) => link.querySelector('.dh-rt')?.textContent)
    expect(titles()).toEqual(start.map((guide) => guide.title))
    await user.click(screen.getByRole('button', { name: /^Sort guides/ }))
    await user.click(screen.getByRole('radio', { name: 'Title' }))
    await user.keyboard('{Escape}')
    expect(titles()).toEqual(start.map((guide) => guide.title).sort((a, b) => a.localeCompare(b, undefined, { sensitivity: 'base', numeric: true })))
    expect(screen.getByRole('region', { name: 'New to Yumdrake? Start here' })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Filter guides' }))
    await user.click(within(screen.getByRole('group', { name: 'Added' })).getByRole('checkbox', { name: /^Last 24 hours/ }))
    await user.keyboard('{Escape}')
    expect(screen.getByText('No guide matches the filters')).toBeInTheDocument()
    expect(screen.getByRole('region', { name: 'New this month' })).toBeInTheDocument()
  })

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

  it('shows the guides of the start group as numbered steps, in order, only when not searching or filtering', async () => {
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    renderApp(<App />, { route: '/how-to' })
    const start = within(await screen.findByRole('region', { name: 'New to Yumdrake? Start here' }))
    const expected = guideDocs.filter((guide) => guide.group === 'start')
    const steps = start.getAllByRole('listitem')
    expect(steps).toHaveLength(expected.length)
    steps.forEach((step, index) => {
      expect(step).toHaveTextContent(`${index + 1}${expected[index]?.title ?? ''}`)
      expect(within(step).getByRole('link')).toHaveAttribute('href', `/how-to/${expected[index]?.slug ?? ''}`)
    })
    await user.click(screen.getByRole('button', { name: /^Deploy/ }))
    expect(screen.queryByRole('region', { name: 'New to Yumdrake? Start here' })).not.toBeInTheDocument()
  })

  it('does not show the start steps or the newest guides while searching', async () => {
    renderApp(<App />, { route: '/how-to?q=restore' })
    await screen.findByRole('status')
    expect(screen.queryByRole('region', { name: 'New to Yumdrake? Start here' })).not.toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'New this month' })).not.toBeInTheDocument()
  })

  it('lists the six newest guides with the date each was added, newest first', async () => {
    renderApp(<App />, { route: '/how-to' })
    const recent = within(await screen.findByRole('region', { name: 'New this month' }))
    const newest = [...guideDocs].sort((a, b) => b.added.localeCompare(a.added)).slice(0, 6)
    const links = recent.getAllByRole('link')
    expect(links).toHaveLength(6)
    newest.forEach((guide, index) => {
      expect(links[index]).toHaveAttribute('href', `/how-to/${guide.slug}`)
      const [year, month, day] = guide.added.split('-').map(Number)
      const shown = new Date(year ?? 0, (month ?? 1) - 1, day).toLocaleDateString('en-US', { month: 'short', day: 'numeric' })
      expect(links[index]).toHaveTextContent(shown)
    })
  })

  it('marks the guides added recently with the New tag in their group', async () => {
    renderApp(<App />, { route: '/how-to' })
    await screen.findByRole('region', { name: 'Deploy' })
    expect(groupCard('Deploy').getByRole('link', { name: /Build a release from several jobs/ })).toHaveTextContent('New')
    expect(groupCard('Deploy').getByRole('link', { name: /Deploy a frontend/ })).not.toHaveTextContent('New')
  })

  it('searches guides, steps and blocks as you type, and keeps the search in the address', async () => {
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    const { location } = renderApp(<App />, { route: '/how-to' })
    await user.type(await screen.findByRole('searchbox', { name: /Search guides, steps and blocks/ }), 'restore')
    expect(location().search).toBe('?q=restore')
    expect(screen.getByRole('status')).toHaveTextContent(/\d+ guides? and \d+ (step or block|steps and blocks) match "restore"/)
    expect(groupCard('When a run goes wrong').getByRole('link', { name: /Restore a previous version/ })).toBeInTheDocument()
    // Which guides mention the word changes with their text, so the expected ones come from the search itself.
    const hits = searchGuides('restore').map((hit) => hit.guide)
    expect(hits.length).toBeLessThan(guideDocs.length)
    for (const group of groups) {
      const expected = hits.filter((guide) => guide.group === group.id).map((guide) => `/how-to/${guide.slug}`)
      const region = screen.queryByRole('region', { name: group.name })
      const shown = region ? within(region).getAllByRole('link').map((link) => link.getAttribute('href')) : []
      expect(shown.sort(), group.name).toEqual(expected.sort())
    }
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

  // A word some guide holds but no step or block does, so only the guides can answer the search.
  const guideOnlyWord = () => ['restore', 'previous version', 'rollback', 'freeze', 'approval', 'schedule', 'token', 'first run', 'monitor', 'notify', 'secret', 'webhook', 'repository'].find((word) => searchGuides(word).length > 0 && searchReference(word).length === 0)

  it('says the filter removed the guides, not that the search found nothing, and counts the choices within the search', async () => {
    const word = guideOnlyWord()
    expect(word).toBeDefined()
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    renderApp(<App />, { route: `/how-to?q=${encodeURIComponent(word!)}&guides-added=24h` })
    expect(await screen.findByText('No guide matches the filters')).toBeInTheDocument()
    expect(screen.queryByText(/Nothing matches/)).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /^Filter guides/ }))
    // The counts are of the guides the search found, not of every guide.
    const now = Date.now()
    const within30Days = (added: string) => Date.parse(added) <= now && now - Date.parse(added) <= 30 * 24 * 3_600_000
    const inSearch = searchGuides(word!).filter((hit) => within30Days(hit.guide.added)).length
    const inCatalog = guideDocs.filter((guide) => within30Days(guide.added)).length
    expect(inSearch).toBeLessThan(inCatalog)
    const month = within(screen.getByRole('group', { name: 'Added' })).getByRole('checkbox', { name: /^Last 30 days/ })
    const count = Number(month.closest('label')?.textContent?.match(/(\d+)$/)?.[1])
    expect(count).toBe(inSearch)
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
