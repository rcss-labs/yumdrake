import { screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { adminMe, viewerMe } from '../../test/server'

describe('a schedule page', () => {
  it('shows the settings, the selection and the firings with outcome, reason and run link', async () => {
    renderApp(<App />, { route: '/schedules/1', me: adminMe })
    expect(await screen.findByRole('heading', { name: 'Weekday evening backend' })).toBeInTheDocument()
    expect(screen.getByText('Mon-Fri 20:00 Europe/Berlin')).toBeInTheDocument()
    expect(screen.getByText(/Backend services|backends/)).toBeInTheDocument()
    expect(screen.getByText(/1\.9\.4/)).toBeInTheDocument()
    const firings = within(screen.getByRole('table', { name: 'Firings' }))
    expect(firings.getByText('created')).toBeInTheDocument()
    expect(firings.getByRole('link', { name: '#104' })).toHaveAttribute('href', '/runs/104')
    expect(firings.getByText('skipped')).toBeInTheDocument()
    expect(firings.getByText('previous run still open')).toBeInTheDocument()
  })

  it('offers Edit only to a person who may manage it', async () => {
    renderApp(<App />, { route: '/schedules/1', me: viewerMe })
    await screen.findByRole('heading', { name: 'Weekday evening backend' })
    expect(screen.queryByRole('link', { name: 'Edit' })).not.toBeInTheDocument()
  })

  it('says so for a schedule that does not exist', async () => {
    renderApp(<App />, { route: '/schedules/99', me: adminMe })
    expect(await screen.findByText('Schedule not found')).toBeInTheDocument()
  })
})
