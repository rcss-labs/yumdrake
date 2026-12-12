import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { ChangeWindowStatus } from '../../api/types'
import { ChangeWindowNote } from './ChangeWindowNote'

const businessHours = { id: 1, name: 'Business hours', description: 'Weekdays 09:00-16:00 Europe/Berlin' }
const night = { id: 2, name: 'Night', description: 'Every day 01:00-03:00 UTC' }

function status(extra: Partial<ChangeWindowStatus>): ChangeWindowStatus {
  return { governed: true, open: false, next_opens_at: null, windows: [businessHours], ...extra }
}

describe('ChangeWindowNote', () => {
  it.each([
    ['is missing', null],
    ['is not sent', undefined],
    ['says the run is not governed', status({ governed: false, open: true })],
  ])('shows nothing when the status %s', (_name, value) => {
    render(<ChangeWindowNote status={value} />)
    expect(screen.queryByText(/change window/i)).not.toBeInTheDocument()
  })

  it('says the run is inside the window and names the windows and their timing', () => {
    render(<ChangeWindowNote status={status({ open: true, windows: [businessHours, night] })} />)
    expect(screen.getByText('Inside the change window (Business hours, Night).')).toBeInTheDocument()
    expect(screen.getByText('Weekdays 09:00-16:00 Europe/Berlin')).toBeInTheDocument()
    expect(screen.getByText('Every day 01:00-03:00 UTC')).toBeInTheDocument()
  })

  it('says the run waits in the queue until the next window opens, with the time and how far away it is', () => {
    const opens = new Date(Date.now() + 3 * 3_600_000).toISOString()
    render(<ChangeWindowNote status={status({ next_opens_at: opens })} />)
    const note = screen.getByText(/Outside the change window \(Business hours\)\./)
    expect(note).toHaveTextContent('The run waits in the queue until the next window opens')
    expect(note).toHaveTextContent(/in 3 hours/)
    expect(note).not.toHaveTextContent('No window opens')
  })

  it('says no window opens in the next 7 days when none is due', () => {
    render(<ChangeWindowNote status={status({ next_opens_at: null })} />)
    expect(screen.getByText(/Outside the change window \(Business hours\)\./)).toHaveTextContent('No window opens in the next 7 days.')
  })
})
