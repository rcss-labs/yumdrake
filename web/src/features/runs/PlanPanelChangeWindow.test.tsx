import { screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { runIds } from '../../test/fixtures'
import { mockState } from '../../test/server'
import { renderApp } from '../../test/render'
import { PlanPanel } from './PlanPanel'

describe('PlanPanel change window', () => {
  it('shows the change window note from the plan', async () => {
    const run = mockState().runs.find((candidate) => candidate.id === runIds.planned)!
    mockState().plans[run.id]!.change_window = {
      governed: true,
      open: false,
      next_opens_at: null,
      windows: [{ id: 1, name: 'Business hours', description: 'Weekdays 09:00-16:00 Europe/Berlin' }],
    }
    renderApp(<PlanPanel run={run} />)
    expect(await screen.findByText(/Outside the change window \(Business hours\)\./)).toBeInTheDocument()
  })
})
