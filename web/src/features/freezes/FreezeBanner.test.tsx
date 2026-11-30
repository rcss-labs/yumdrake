import { screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { Freeze } from '../../api/types'
import { exactTime } from '../../ui'
import { renderApp } from '../../test/render'
import { adminMe, mockState } from '../../test/server'
import { FreezeBanner } from './FreezeBanner'

const until = exactTime('2026-11-30T18:00:00Z')

function addFreeze(environment: string, jobs: string[], reason = 'Disk swap') {
  const freeze: Freeze = {
    id: 3,
    environment,
    jobs,
    reason,
    created_by_name: 'Dana Levi',
    created_at: '2026-11-27T08:00:00Z',
    expires_at: '2026-11-28T08:00:00Z',
    ended_at: null,
    ended_by_name: '',
  }
  mockState().freezes.push(freeze)
}

describe('the freeze banner', () => {
  it('names the environment, the time and the reason', async () => {
    renderApp(<FreezeBanner environment="prod-01" />, { me: adminMe })
    expect(await screen.findByText(`Deployments to prod-01 are frozen until ${until}: Quarter-end change freeze`)).toBeInTheDocument()
  })

  it('links to the freezes screen', async () => {
    renderApp(<FreezeBanner environment="prod-01" />, { me: adminMe })
    expect(await screen.findByRole('link', { name: 'See all freezes' })).toHaveAttribute('href', '/freezes')
  })

  it('does not match another environment', async () => {
    addFreeze('hetzner-01', [])
    renderApp(<FreezeBanner environment="hetzner-01" />, { me: adminMe })
    expect(await screen.findByText(/Disk swap/)).toBeInTheDocument()
    expect(screen.queryByText(/Quarter-end/)).not.toBeInTheDocument()
  })

  it('shows an all-jobs freeze for any job', async () => {
    renderApp(<FreezeBanner environment="prod-01" job="deploy-billing" />, {
      me: adminMe,
    })
    expect(await screen.findByText(/Quarter-end/)).toBeInTheDocument()
  })

  it('shows a job freeze only for a listed job, and names the jobs', async () => {
    addFreeze('hetzner-01', ['deploy-billing'])
    renderApp(<FreezeBanner environment="hetzner-01" job="deploy-billing" />, {
      me: adminMe,
    })
    expect(
      await screen.findByText(
        `Deployments of deploy-billing to hetzner-01 are frozen until ${exactTime('2026-11-28T08:00:00Z')}: Disk swap`,
      ),
    ).toBeInTheDocument()
  })

  it('hides a job freeze from another job', async () => {
    addFreeze('hetzner-01', ['deploy-billing'])
    const { container } = renderApp(<FreezeBanner environment="hetzner-01" job="deploy-backend" />, { me: adminMe })
    await new Promise((resolve) => setTimeout(resolve, 50))
    expect(screen.queryByText(/are frozen/)).not.toBeInTheDocument()
    expect(container.querySelector('.ui-note')).toBeNull()
  })

  it('shows a job freeze when the screen does not know the job', async () => {
    addFreeze('hetzner-01', ['deploy-billing'])
    renderApp(<FreezeBanner environment="hetzner-01" />, { me: adminMe })
    expect(await screen.findByText(/Disk swap/)).toBeInTheDocument()
  })

  it('shows one banner per matching freeze', async () => {
    addFreeze('prod-01', ['deploy-billing'])
    renderApp(<FreezeBanner environment="prod-01" job="deploy-billing" />, {
      me: adminMe,
    })
    expect(await screen.findAllByText(/are frozen until/)).toHaveLength(2)
  })

  it('shows nothing when no active freeze matches, and ignores ended ones', async () => {
    const { container } = renderApp(<FreezeBanner environment="preprod-01" />, {
      me: adminMe,
    })
    await new Promise((resolve) => setTimeout(resolve, 50))
    expect(screen.queryByText(/are frozen/)).not.toBeInTheDocument()
    expect(container.querySelector('.ui-note')).toBeNull()
  })
})
