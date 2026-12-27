import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { reference } from '../../docs/catalog'
import { renderApp } from '../../test/render'

describe('the steps and blocks screen', () => {
  it('lists every step and block by category, and shows the first entry when none is chosen', async () => {
    renderApp(<App />, { route: '/reference' })
    expect(await screen.findByRole('heading', { level: 1, name: 'Steps and blocks' })).toBeInTheDocument()
    const list = within(screen.getByRole('navigation', { name: 'Steps and blocks list' }))
    expect(list.getAllByRole('link')).toHaveLength(reference.length)
    expect(list.getByText('Blocks on a job')).toBeInTheDocument()
    expect(list.getByRole('link', { name: /^ecs-deploy/ })).toHaveAttribute('aria-current', 'page')
    expect(screen.getByRole('heading', { level: 2, name: 'ecs-deploy' })).toBeInTheDocument()
  })

  it('shows the entry with its kind and the documentation text of its section, from a direct address', async () => {
    renderApp(<App />, { route: '/reference/run-job' })
    const article = within(await screen.findByRole('article'))
    expect(article.getByRole('heading', { level: 2, name: 'run-job' })).toBeInTheDocument()
    expect(article.getByText('step')).toBeInTheDocument()
    expect(article.getByRole('region', { name: 'yaml example' }).textContent).toContain('use: run-job')
    expect(screen.getByRole('navigation', { name: 'Steps and blocks list' })).toBeInTheDocument()
    expect(within(screen.getByRole('navigation', { name: 'Steps and blocks list' })).getByRole('link', { name: /^run-job/ })).toHaveAttribute('aria-current', 'page')
  })

  it('names the guides that use it and links back to them', async () => {
    renderApp(<App />, { route: '/reference/run-job' })
    const guides = within(await screen.findByRole('navigation', { name: 'Used in these guides' }))
    expect(guides.getByRole('link', { name: 'Build a release from several jobs' })).toHaveAttribute('href', '/how-to/build-a-release-from-several-jobs')
  })

  it('shows the kind, category and date added beside the text', async () => {
    renderApp(<App />, { route: '/reference/run-job' })
    const entry = reference.find((item) => item.id === 'run-job')
    const meta = within(await screen.findByRole('complementary', { name: 'About this entry' }))
    expect(meta.getByText('Kind').nextElementSibling).toHaveTextContent('step')
    expect(meta.getByText('Category').nextElementSibling).toHaveTextContent(entry?.category ?? '')
    const [year, month, day] = (entry?.added ?? '').split('-').map(Number)
    expect(meta.getByText('Added').nextElementSibling).toHaveTextContent(
      new Date(year ?? 0, (month ?? 1) - 1, day).toLocaleDateString('en-US', { month: 'short', day: 'numeric', year: 'numeric' }),
    )
    expect(screen.getByRole('heading', { level: 2, name: 'run-job' }).parentElement).toHaveTextContent(`step \u00b7 ${entry?.category ?? ''}`)
  })

  it('puts the list behind a "Browse" toggle that reports whether it is open', async () => {
    const user = userEvent.setup()
    renderApp(<App />, { route: '/reference' })
    const toggle = await screen.findByRole('button', { name: `Browse ${reference.length} steps and blocks` })
    const panel = document.getElementById(toggle.getAttribute('aria-controls') ?? '')
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(panel).toHaveAttribute('data-open', 'false')
    await user.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(panel).toHaveAttribute('data-open', 'true')
    expect(panel).toContainElement(screen.getByRole('navigation', { name: 'Steps and blocks list' }))
  })

  it('shows the count of each category beside its name', async () => {
    renderApp(<App />, { route: '/reference' })
    const list = within(await screen.findByRole('navigation', { name: 'Steps and blocks list' }))
    const count = reference.filter((item) => item.category === 'Blocks on a job').length
    expect(list.getByText('Blocks on a job').parentElement).toHaveTextContent(`Blocks on a job${count}`)
  })

  it('links to the same section in the full guide where the section lives in one', async () => {
    renderApp(<App />, { route: '/reference/ecs-deploy' })
    expect(await screen.findByRole('link', { name: 'Read it in the guide' })).toHaveAttribute('href', '/how-to/write-the-yaml-files#action-ecs-deploy')
  })

  it('shows two sections one after the other when an entry has two', async () => {
    renderApp(<App />, { route: '/reference/on_success' })
    expect(await screen.findByRole('heading', { level: 2, name: 'on_success' })).toBeInTheDocument()
    expect(screen.getByRole('article')).toHaveTextContent('steps that run only after a run whose ordinary steps all succeeded')
  })

  it('filters the list with the text in the box, and keeps it in the address', async () => {
    const user = userEvent.setup()
    const { location } = renderApp(<App />, { route: '/reference' })
    await user.type(await screen.findByRole('searchbox', { name: /Filter steps and blocks/ }), 'run-job')
    expect(location().search).toBe('?q=run-job')
    const list = within(screen.getByRole('navigation', { name: 'Steps and blocks list' }))
    expect(list.getAllByRole('link')[0]).toHaveTextContent('run-job')
    expect(list.queryByRole('link', { name: /^ecs-deploy/ })).not.toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent(/\d+ (step or block|steps and blocks) match "run-job"/)
  })

  it('filters the list by kind and sorts the entries inside each category', async () => {
    const user = userEvent.setup()
    const { location } = renderApp(<App />, { route: '/reference' })
    await screen.findByRole('heading', { level: 1, name: 'Steps and blocks' })
    const list = within(screen.getByRole('navigation', { name: 'Steps and blocks list' }))
    await user.click(screen.getByRole('button', { name: 'Filter steps and blocks' }))
    await user.click(within(screen.getByRole('group', { name: 'Kind' })).getByRole('checkbox', { name: /^step \d/ }))
    await user.keyboard('{Escape}')
    expect(location().search).toContain('kind=step')
    const steps = reference.filter((entry) => entry.kind === 'step')
    expect(list.getAllByRole('link')).toHaveLength(steps.length)
    await user.click(screen.getByRole('button', { name: /^Sort steps and blocks/ }))
    await user.click(screen.getByRole('radio', { name: 'Name' }))
    await user.click(screen.getByRole('button', { name: 'Z to A' }))
    await user.keyboard('{Escape}')
    const names = list.getAllByRole('link').map((link) => link.textContent!.replace(/New$/, ''))
    const firstCategory = steps.filter((entry) => entry.category === steps.find((candidate) => candidate.id === names[0])?.category).map((entry) => entry.id).sort((a, b) => b.localeCompare(a, undefined, { sensitivity: 'base', numeric: true }))
    // Empty lists would make the comparison below hold for nothing.
    expect(steps.length).toBeGreaterThan(0)
    expect(names.length).toBe(steps.length)
    expect(firstCategory.length).toBeGreaterThan(0)
    expect(names.slice(0, firstCategory.length)).toEqual(firstCategory)
  })

  it('keeps the filter when an entry is opened', async () => {
    const user = userEvent.setup()
    const { location } = renderApp(<App />, { route: '/reference?q=run-job' })
    await user.click(await screen.findByRole('link', { name: /^run-job/ }))
    expect(location().pathname).toBe('/reference/run-job')
    expect(location().search).toBe('?q=run-job')
  })

  it('says so, with a way to clear the filter, when nothing matches', async () => {
    const user = userEvent.setup()
    const { location } = renderApp(<App />, { route: '/reference?q=zzzzqqqq' })
    expect(await screen.findByText(/No step or block matches/)).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Clear the filter' }))
    expect(location().search).toBe('')
    expect(within(screen.getByRole('navigation', { name: 'Steps and blocks list' })).getAllByRole('link')).toHaveLength(reference.length)
  })

  it('focuses the filter box on /', async () => {
    const user = userEvent.setup()
    renderApp(<App />, { route: '/reference' })
    const box = await screen.findByRole('searchbox', { name: /Filter steps and blocks/ })
    await user.keyboard('/')
    expect(box).toHaveFocus()
  })

  it('shows the not-found state with a link to the list for an unknown entry', async () => {
    renderApp(<App />, { route: '/reference/no-such-step' })
    expect(await screen.findByRole('heading', { level: 1, name: 'Step or block not found' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'All steps and blocks' })).toHaveAttribute('href', '/reference')
  })

  it('moves focus and view to the entry when another one is opened, but not on the first load', async () => {
    const user = userEvent.setup()
    const scrolled: string[] = []
    Element.prototype.scrollIntoView = function scrollIntoView(this: Element) {
      scrolled.push(this.id)
    }
    try {
      renderApp(<App />, { route: '/reference/ecs-deploy' })
      const first = await screen.findByRole('heading', { level: 2, name: 'ecs-deploy' })
      expect(first).not.toHaveFocus()
      expect(scrolled).toEqual([])
      await user.click(screen.getByRole('link', { name: /^verify/ }))
      const next = await screen.findByRole('heading', { level: 2, name: 'verify' })
      expect(next).toHaveFocus()
      expect(scrolled).toEqual(['ref-entry-id'])
    } finally {
      Reflect.deleteProperty(Element.prototype, 'scrollIntoView')
    }
  })
})
