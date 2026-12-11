import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { AssistantAlert } from '../../api/types'
import { assistantUsageFixture } from '../../test/assistantUsageFixtures'
import { AssistantAlerts } from './AssistantAlerts'

const overPace: AssistantAlert = { kind: 'over_pace', severity: 'warning', projected_usd: 177.8 }

function setup(alerts: AssistantAlert[]) {
  const onOpenActivity = vi.fn()
  const onOpenSettings = vi.fn()
  render(<AssistantAlerts usage={{ ...assistantUsageFixture, alerts }} onOpenActivity={onOpenActivity} onOpenSettings={onOpenSettings} />)
  return { onOpenActivity, onOpenSettings }
}

describe('AssistantAlerts', () => {
  it('renders nothing when there are no alerts', () => {
    setup([])
    expect(screen.queryByRole('region', { name: 'Alerts' })).not.toBeInTheDocument()
  })

  it('says what the error burst was and opens the activity filtered to errors', async () => {
    const { onOpenActivity } = setup(assistantUsageFixture.alerts)
    expect(screen.getByText(/21 errors happened on/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'See those answers' }))
    expect(onOpenActivity).toHaveBeenCalledWith({ outcome: 'error' })
  })

  it('writes the day as the Overview does, day before month', () => {
    setup([{ kind: 'error_burst', severity: 'error', day: '2026-12-09', count: 21 }])
    expect(screen.getByText('21 errors happened on 9 Dec.')).toBeInTheDocument()
  })

  it('names the person at the daily limit and opens the settings', async () => {
    const { onOpenSettings } = setup(assistantUsageFixture.alerts)
    expect(screen.getByText('Noa Ben-David reached a limit 9 times in the last 7 days.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Change limits' }))
    expect(onOpenSettings).toHaveBeenCalledTimes(1)
  })

  it('warns when the month is on pace to pass the cap', async () => {
    const { onOpenSettings } = setup([overPace])
    expect(screen.getByText(/will spend \$177\.80, over the \$150\.00 cap/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Change limits' }))
    expect(onOpenSettings).toHaveBeenCalled()
  })

  it('marks errors as alerts for assistive technology and warnings as plain content', () => {
    setup([...assistantUsageFixture.alerts, overPace])
    expect(screen.getAllByRole('alert')).toHaveLength(1)
  })
})
