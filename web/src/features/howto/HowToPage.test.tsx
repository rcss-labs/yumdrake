import { screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'

describe('the how-to page', () => {
  it('has one page title and the guide as its article', async () => {
    renderApp(<App />, { route: '/how-to' })
    expect(await screen.findByRole('heading', { level: 1, name: 'How-To use Yumdrake' })).toBeInTheDocument()
    expect(screen.getAllByRole('heading', { level: 1 })).toHaveLength(1)
    expect(screen.getByRole('heading', { name: 'Write the YAML files' })).toBeInTheDocument()
  })

  it('has an on-page navigation linking to the steps', async () => {
    renderApp(<App />, { route: '/how-to' })
    const nav = await screen.findByRole('navigation', { name: 'On this page' })
    expect(within(nav).getByRole('link', { name: 'Step 1: accounts.yaml' })).toHaveAttribute('href', '#step-1-accountsyaml')
    expect(within(nav).getByRole('link', { name: 'Step 2: a service file' })).toHaveAttribute('href', '#step-2-a-service-file')
    expect(within(nav).getByRole('link', { name: 'Step 3: a job file' })).toHaveAttribute('href', '#step-3-a-job-file')
    expect(screen.getByRole('heading', { name: 'Step 3: a job file' })).toHaveAttribute('id', 'step-3-a-job-file')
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
  })
})
