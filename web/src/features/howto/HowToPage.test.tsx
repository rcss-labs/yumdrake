import { screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'

afterEach(() => {
  vi.restoreAllMocks()
  Reflect.deleteProperty(Element.prototype, 'scrollIntoView')
})

describe('the how-to page', () => {
  it('has one page title and the guide as its article', async () => {
    renderApp(<App />, { route: '/how-to' })
    expect(await screen.findByRole('heading', { level: 1, name: 'Docs / How-To' })).toBeInTheDocument()
    expect(screen.getAllByRole('heading', { level: 1 })).toHaveLength(1)
    expect(screen.getByRole('heading', { name: 'Write the YAML files' })).toBeInTheDocument()
  })

  it('has an on-page navigation linking to the steps', async () => {
    renderApp(<App />, { route: '/how-to' })
    const nav = await screen.findByRole('navigation', { name: 'On this page' })
    expect(within(nav).getByRole('link', { name: 'Accounts' })).toHaveAttribute('href', '#accounts')
    expect(within(nav).getByRole('link', { name: 'Services' })).toHaveAttribute('href', '#services')
    expect(within(nav).getByRole('link', { name: 'Jobs' })).toHaveAttribute('href', '#jobs')
    expect(screen.getByRole('heading', { name: 'Jobs' })).toHaveAttribute('id', 'jobs')
  })

  it('shows the examples and the tables of the guide', async () => {
    renderApp(<App />, { route: '/how-to' })
    const regions = await screen.findAllByRole('region', { name: 'yaml example' })
    expect(regions.some((region) => region.textContent?.includes('kind: Accounts'))).toBe(true)
    expect(screen.getAllByRole('columnheader', { name: 'The question it answers' }).length).toBeGreaterThan(0)
  })

  it('uses only Markdown the renderer supports: no marker is left in the text', async () => {
    renderApp(<App />, { route: '/how-to' })
    const article = await screen.findByRole('article')
    const text = article.textContent ?? ''
    for (const marker of ['```', '**', '| ---', '](']) {
      expect(text, `leftover ${marker}`).not.toContain(marker)
    }
    const unparsedBlocks = within(article)
      .queryAllByRole('paragraph')
      .map((paragraph) => paragraph.textContent ?? '')
      .filter((paragraph) => /^(#{1,6} |> |\|)/.test(paragraph))
    expect(unparsedBlocks).toEqual([])
  })

  it('scrolls to the heading named in the address when opened directly', async () => {
    const scrolled: string[] = []
    Element.prototype.scrollIntoView = function scrollIntoView(this: Element) {
      scrolled.push(this.id)
    }
    renderApp(<App />, { route: '/how-to#jobs' })
    await screen.findByRole('heading', { name: 'Jobs' })
    expect(scrolled).toEqual(['jobs'])
  })

  it('still shows the guide when the address has a broken or unknown heading', async () => {
    renderApp(<App />, { route: '/how-to#%E0' })
    expect(await screen.findByRole('heading', { level: 1, name: 'Docs / How-To' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Write the YAML files' })).toBeInTheDocument()
  })
})
