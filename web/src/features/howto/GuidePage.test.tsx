import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { App } from '../../App'
import { guides } from '../../docs/catalog'
import { guideBySlug } from '../../docs/documents'
import { renderApp } from '../../test/render'

afterEach(() => {
  Reflect.deleteProperty(Element.prototype, 'scrollIntoView')
})

describe('the guide reader', () => {
  it('shows the guide with its own title as the one page title, its examples and its tables', async () => {
    renderApp(<App />, { route: '/how-to/write-the-yaml-files' })
    expect(await screen.findByRole('heading', { level: 1, name: 'Write the YAML files' })).toBeInTheDocument()
    expect(screen.getAllByRole('heading', { level: 1 })).toHaveLength(1)
    const regions = screen.getAllByRole('region', { name: 'yaml example' })
    expect(regions.some((region) => region.textContent?.includes('kind: Accounts'))).toBe(true)
    expect(screen.getAllByRole('columnheader', { name: 'The question it answers' }).length).toBeGreaterThan(0)
    expect(screen.getAllByRole('button', { name: 'Copy' }).length).toBeGreaterThan(0)
  })

  it('uses only Markdown the renderer supports: no marker is left in the text', async () => {
    renderApp(<App />, { route: '/how-to/write-the-yaml-files' })
    const article = await screen.findByRole('article')
    const text = article.textContent ?? ''
    for (const marker of ['```', '**', '| ---', '](']) {
      expect(text, `leftover ${marker}`).not.toContain(marker)
    }
  })

  it('has an on-page navigation to the sections, with the sub-sections of the long YAML guide', async () => {
    renderApp(<App />, { route: '/how-to/write-the-yaml-files' })
    const nav = within(await screen.findByRole('navigation', { name: 'On this page' }))
    expect(nav.getByRole('link', { name: 'Accounts' })).toHaveAttribute('href', '#accounts')
    expect(nav.getByRole('link', { name: 'What a label is for' })).toHaveAttribute('href', '#what-a-label-is-for')
    expect(screen.getByRole('heading', { name: 'Jobs' })).toHaveAttribute('id', 'jobs')
  })

  it('lists the guides of the same group with the current one marked, and a way back to all guides', async () => {
    renderApp(<App />, { route: '/how-to/deploy-from-the-web' })
    const nav = within(await screen.findByRole('navigation', { name: 'Guides in this group' }))
    expect(nav.getByRole('link', { name: 'Deploy from the web' })).toHaveAttribute('aria-current', 'page')
    expect(nav.getByRole('link', { name: 'Write the YAML files' })).not.toHaveAttribute('aria-current')
    expect(nav.queryByRole('link', { name: 'Schedule a run' })).not.toBeInTheDocument()
    expect(nav.getByRole('link', { name: 'All guides' })).toHaveAttribute('href', '/how-to')
  })

  it('opens with the title, the summary as its lead, and the text below without a second title', async () => {
    renderApp(<App />, { route: '/how-to/deploy-from-the-web' })
    const article = within(await screen.findByRole('article'))
    expect(article.getByRole('heading', { level: 1, name: 'Deploy from the web' })).toBeInTheDocument()
    expect(article.getByText(guideBySlug('deploy-from-the-web')?.summary ?? '')).toBeInTheDocument()
  })

  it('puts the guides of the group behind a toggle that reports whether it is open', async () => {
    const user = userEvent.setup()
    renderApp(<App />, { route: '/how-to/deploy-from-the-web' })
    const toggle = await screen.findByRole('button', { name: 'Start here \u00b7 4 guides' })
    const list = screen.getByRole('navigation', { name: 'Guides in this group' })
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(toggle).toHaveAttribute('aria-controls', list.id)
    expect(list).toHaveAttribute('data-open', 'false')
    await user.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(list).toHaveAttribute('data-open', 'true')
    await user.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
  })

  it('has a collapsible "On this page" box that lists the sections once opened', async () => {
    const user = userEvent.setup()
    renderApp(<App />, { route: '/how-to/write-the-yaml-files' })
    const toggle = await screen.findByRole('button', { name: 'On this page' })
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    const article = within(screen.getByRole('article'))
    expect(article.queryByRole('link', { name: 'Accounts' })).not.toBeInTheDocument()
    await user.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(article.getByRole('link', { name: 'Accounts' })).toHaveAttribute('href', '#accounts')
  })

  it('shows a breadcrumb with the group and the title', async () => {
    renderApp(<App />, { route: '/how-to/schedule-a-run' })
    const crumbs = within(await screen.findByRole('navigation', { name: 'Breadcrumb' }))
    expect(crumbs.getByRole('link', { name: 'How-to' })).toHaveAttribute('href', '/how-to')
    expect(crumbs.getByText('Automate and notify')).toBeInTheDocument()
    expect(crumbs.getByText('Schedule a run')).toBeInTheDocument()
  })

  it('links the steps and blocks the guide uses to the reference screen', async () => {
    renderApp(<App />, { route: '/how-to/build-a-release-from-several-jobs' })
    const uses = within(await screen.findByRole('navigation', { name: 'Steps and blocks in this guide' }))
    expect(uses.getByRole('link', { name: 'run-job' })).toHaveAttribute('href', '/reference/run-job')
    expect(uses.getByRole('link', { name: 'needs' })).toHaveAttribute('href', '/reference/needs')
  })

  it('links to the previous and the next guide in catalog order, across groups', async () => {
    renderApp(<App />, { route: '/how-to/find-anything-with-the-keyboard' })
    const pager = within(await screen.findByRole('navigation', { name: 'Previous and next guide' }))
    expect(pager.getByRole('link', { name: /Previous.*Deploy from the CLI or a pipeline/ })).toHaveAttribute('href', '/how-to/deploy-from-the-cli-or-a-pipeline')
    expect(pager.getByRole('link', { name: /Next.*Deploy a frontend/ })).toHaveAttribute('href', '/how-to/deploy-a-frontend')
  })

  it('has no Previous on the first guide and no Next on the last', async () => {
    const first = renderApp(<App />, { route: '/how-to/write-the-yaml-files' })
    const pager = within(await screen.findByRole('navigation', { name: 'Previous and next guide' }))
    expect(pager.queryByRole('link', { name: /Previous/ })).not.toBeInTheDocument()
    first.unmount()
    // The last guide in catalog order, so a guide added at the end does not break this test.
    const last = (guides[guides.length - 1]?.file ?? '').replace(/\.md$/, '')
    renderApp(<App />, { route: `/how-to/${last}` })
    expect(within(await screen.findByRole('navigation', { name: 'Previous and next guide' })).queryByRole('link', { name: /Next/ })).not.toBeInTheDocument()
  })

  it('turns a link to another guide or to the reference into a link of the application', async () => {
    renderApp(<App />, { route: '/how-to/pass-a-value-from-one-step-to-the-next' })
    const article = within(await screen.findByRole('article'))
    expect(article.getAllByRole('link').some((link) => link.getAttribute('href') === '/reference/outputs')).toBe(true)
  })

  it('scrolls to the heading named in the address when opened directly', async () => {
    const scrolled: string[] = []
    Element.prototype.scrollIntoView = function scrollIntoView(this: Element) {
      scrolled.push(this.id)
    }
    renderApp(<App />, { route: '/how-to/write-the-yaml-files#jobs' })
    await screen.findByRole('heading', { name: 'Jobs' })
    expect(scrolled).toContain('jobs')
  })

  it('still shows the guide when the address has a broken or unknown heading', async () => {
    renderApp(<App />, { route: '/how-to/write-the-yaml-files#%E0' })
    expect(await screen.findByRole('heading', { level: 1, name: 'Write the YAML files' })).toBeInTheDocument()
  })

  it('shows the not-found state inside the how-to frame, with a link back to the guides', async () => {
    renderApp(<App />, { route: '/how-to/no-such-guide' })
    expect(await screen.findByRole('heading', { level: 1, name: 'Guide not found' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'All guides' })).toHaveAttribute('href', '/how-to')
    expect(vi.isMockFunction(Element.prototype.scrollIntoView)).toBe(false)
  })
})
