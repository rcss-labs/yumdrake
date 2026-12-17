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
    expect(rowValue('Deployment')).toBe('blue/green, bake time 15 min')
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
    expect(rowValue('Deployment')).toBe('In progress, rolling')
    expect(rowValue('Stage')).toBe('baking')
    expect(rowValue('Reason')).toBe('Waiting for the bake time to finish')
  })

  it.each([
    ['ROLLBACK_SUCCESSFUL', 'Rolled back, blue/green'],
    ['ROLLBACK_IN_PROGRESS', 'Rolling back, blue/green'],
  ])('says in plain words that ECS went back (%s)', (status, text) => {
    render(<ECSRolloutResult rollout={{ strategy: 'BLUE_GREEN', status }} />)
    expect(rowValue('Deployment')).toBe(text)
  })

  it('shows the circuit breaker verdict', () => {
    render(<ECSRolloutResult rollout={{ strategy: 'ROLLING', circuit_breaker: { status: 'TRIGGERED', failures: 3, threshold: 3 } }} />)
    expect(rowValue('Circuit breaker')).toBe('Triggered: 3 of 3 failed tasks')
  })

  it('shows triggered alarms', () => {
    render(<ECSRolloutResult rollout={{ strategy: 'ROLLING', alarms: { status: 'TRIGGERED', triggered: ['web-5xx', 'web-latency'] } }} />)
    expect(rowValue('Alarms')).toBe('Triggered (web-5xx, web-latency)')
  })

  it('shows the alarm status alone without triggered alarms', () => {
    render(<ECSRolloutResult rollout={{ strategy: 'ROLLING', alarms: { status: 'MONITORING_COMPLETE', triggered: [] } }} />)
    expect(rowValue('Alarms')).toBe('Monitoring complete')
  })

  it('leaves out a circuit breaker and alarms the service does not use', () => {
    render(
      <ECSRolloutResult
        rollout={{ strategy: 'ROLLING', status: 'SUCCESSFUL', circuit_breaker: { status: 'DISABLED', failures: 0, threshold: 0 }, alarms: { status: 'DISABLED' } }}
      />,
    )
    expect(rowValue('Deployment')).toBe('Successful, rolling')
    expect(rowValue('Circuit breaker')).toBeNull()
    expect(rowValue('Alarms')).toBeNull()
  })

  it('shows rolling for an empty strategy', () => {
    render(<ECSRolloutResult rollout={{ strategy: '' }} />)
    expect(rowValue('Deployment')).toBe('rolling')
  })

  it('shows no bake time for a rolling service', () => {
    render(<ECSRolloutResult rollout={{ strategy: 'ROLLING', bake_time_minutes: 0 }} />)
    expect(rowValue('Deployment')).toBe('rolling')
  })

  it('shows the rollback reason', () => {
    render(<ECSRolloutResult rollout={{ strategy: 'ROLLING', rollback: { reason: 'Alarm web-5xx went into ALARM' } }} />)
    expect(rowValue('Rollback')).toBe('Alarm web-5xx went into ALARM')
  })

  it('shows a restore whose ECS rollback has succeeded', () => {
    render(<ECSRolloutResult rollout={{ strategy: 'ROLLING', via: 'ecs-rollback', status: 'ROLLBACK_SUCCESSFUL' }} />)
    expect(rowValue('Restore')).toBe('ECS rolled back the deployment in progress')
  })

  it('shows a restore whose ECS rollback is still running', () => {
    render(<ECSRolloutResult rollout={{ strategy: 'ROLLING', via: 'ecs-rollback', status: 'ROLLBACK_IN_PROGRESS' }} />)
    expect(rowValue('Restore')).toBe('ECS is rolling back the deployment in progress')
  })

  it('lists lifecycle hooks and warns about a waiting pause hook', () => {
    const rollout: ECSRollout = {
      strategy: 'LINEAR',
      hooks: [
        { id: 'smoke', target: 'billing-smoke-fn', target_type: 'AWS_LAMBDA', status: 'SUCCEEDED' },
        { id: 'pause', target_type: 'PAUSE', status: 'AWAITING_ACTION' },
      ],
    }
    render(<ECSRolloutResult rollout={rollout} />)
    const table = screen.getByRole('table', { name: 'Lifecycle hooks' })
    expect(within(table).getAllByRole('columnheader').map((header) => header.textContent)).toEqual(['Hook', 'Target', 'Status'])
    const rows = within(table).getAllByRole('row').slice(1)
    expect(rows.map((row) => within(row).getAllByRole('cell').map((cell) => cell.textContent))).toEqual([
      ['smoke', 'billing-smoke-fn', 'Succeeded'],
      ['pause', 'PAUSE', 'Awaiting action'],
    ])
    expect(screen.getByText('A pause hook is waiting: continue or roll back the deployment in ECS.')).toBeInTheDocument()
  })

  it('names the hooks table after the service deployment it belongs to', () => {
    render(
      <ECSRolloutResult
        rollout={{
          strategy: 'BLUE_GREEN',
          service_deployment: 'arn:aws:ecs:us-east-1:111122223333:service-deployment/yumdrake/api/ABC123',
          hooks: [{ id: 'smoke', target_type: 'AWS_LAMBDA', status: 'SUCCEEDED' }],
        }}
      />,
    )
    expect(screen.getByRole('table', { name: 'Lifecycle hooks of ABC123' })).toBeInTheDocument()
  })

  it('shows no pause note when no hook is waiting', () => {
    render(<ECSRolloutResult rollout={{ strategy: 'LINEAR', hooks: [{ id: 'smoke', target_type: 'AWS_LAMBDA', status: 'SUCCEEDED' }] }} />)
    expect(screen.queryByText(/A pause hook is waiting/)).not.toBeInTheDocument()
  })

  it('omits rows without data', () => {
    render(<ECSRolloutResult rollout={{ strategy: 'ROLLING' }} />)
    expect(rowValue('Deployment')).toBe('rolling')
    for (const label of ['Stage', 'Reason', 'Circuit breaker', 'Alarms', 'Rollback', 'Restore']) {
      expect(rowValue(label)).toBeNull()
    }
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
  })
})
