import { render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { ECSRollout } from '../../api/types'
import { ECSRolloutResult } from './ECSRolloutResult'

// The value shown beside a row label, or null when the row is absent.
function rowValue(label: string): string | null {
  const term = screen.queryByText(label, { selector: 'dt' })
  return term?.nextElementSibling?.textContent ?? null
}

describe('ECSRolloutResult', () => {
  it('shows strategy and bake time', () => {
    render(<ECSRolloutResult rollout={{ strategy: 'BLUE_GREEN', bake_time_minutes: 15 }} />)
    expect(rowValue('Strategy')).toBe('blue/green, bake time 15 min')
  })

  it('shows the deployment status, stage and reason', () => {
    render(
      <ECSRolloutResult
        rollout={{
          strategy: 'ROLLING',
          status: 'IN_PROGRESS',
          stage: 'BAKE_TIME',
          status_reason: 'Waiting for the bake time to finish',
        }}
      />,
    )
    expect(rowValue('ECS deployment')).toBe('IN_PROGRESS · stage BAKE_TIME — Waiting for the bake time to finish')
  })

  it('shows the circuit breaker verdict', () => {
    render(<ECSRolloutResult rollout={{ strategy: 'ROLLING', circuit_breaker: { status: 'TRIPPED', failures: 3, threshold: 3 } }} />)
    expect(rowValue('Circuit breaker')).toBe('TRIPPED: 3 of 3 failed tasks')
  })

  it('shows triggered alarms', () => {
    render(<ECSRolloutResult rollout={{ strategy: 'ROLLING', alarms: { status: 'FAILED', triggered: ['web-5xx', 'web-latency'] } }} />)
    expect(rowValue('Alarms')).toBe('FAILED (web-5xx, web-latency)')
  })

  it('shows the rollback reason', () => {
    render(<ECSRolloutResult rollout={{ strategy: 'ROLLING', rollback: { reason: 'Alarm web-5xx went into ALARM' } }} />)
    expect(rowValue('Rollback')).toBe('Alarm web-5xx went into ALARM')
  })

  it('shows a restore done with ECS rollback', () => {
    render(<ECSRolloutResult rollout={{ strategy: 'ROLLING', via: 'ecs-rollback' }} />)
    expect(rowValue('Restore')).toBe('ECS rolled back the deployment in progress')
  })

  it('lists lifecycle hooks and warns about a waiting pause hook', () => {
    const rollout: ECSRollout = {
      strategy: 'LINEAR',
      hooks: [
        { id: 'smoke', target: 'billing-smoke-fn', target_type: 'LAMBDA', status: 'SUCCEEDED' },
        { id: 'pause', target_type: 'LAMBDA', status: 'AWAITING_ACTION' },
      ],
    }
    render(<ECSRolloutResult rollout={rollout} />)
    const table = screen.getByRole('table', { name: 'Lifecycle hooks' })
    expect(within(table).getAllByRole('columnheader').map((header) => header.textContent)).toEqual(['Hook', 'Target', 'Status'])
    const rows = within(table).getAllByRole('row').slice(1)
    expect(rows.map((row) => within(row).getAllByRole('cell').map((cell) => cell.textContent))).toEqual([
      ['smoke', 'billing-smoke-fn', 'SUCCEEDED'],
      ['pause', 'LAMBDA', 'AWAITING_ACTION'],
    ])
    expect(screen.getByText('A pause hook is waiting: continue or roll back the deployment in ECS.')).toBeInTheDocument()
  })

  it('omits rows without data', () => {
    render(<ECSRolloutResult rollout={{ strategy: 'ROLLING' }} />)
    expect(rowValue('Strategy')).toBe('rolling')
    for (const label of ['ECS deployment', 'Circuit breaker', 'Alarms', 'Rollback', 'Restore']) {
      expect(rowValue(label)).toBeNull()
    }
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
  })
})
