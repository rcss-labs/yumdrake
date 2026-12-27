import type { StepStats } from '../../api/types'
import type { ListField } from '../../ui'

const flakyLabels: Record<string, string> = { flaky: 'Flaky', steady: 'Not flaky' }
const failureLabels: Record<string, string> = { failing: 'Has failures', clean: 'No failures' }

/** The filters and sorts every level of step health shares for the figures of a step type or one of its groups. */
export function statFields<Row extends StepStats>(): ListField<Row>[] {
  return [
    { key: 'flaky', label: 'Flaky', values: (row) => (row.flaky ? 'flaky' : 'steady'), valueLabel: (value) => flakyLabels[value] ?? value },
    {
      key: 'failures',
      label: 'Failures',
      values: (row) => (row.failed_attempts > 0 ? 'failing' : 'clean'),
      valueLabel: (value) => failureLabels[value] ?? value,
    },
    { key: 'attempts', label: 'Attempts', kind: 'number', sort: (row) => row.attempts },
    { key: 'failure_rate', label: 'Failure rate', kind: 'number', sort: (row) => row.failure_rate },
    { key: 'passed_on_retry', label: 'Passed on retry', kind: 'number', sort: (row) => row.pass_on_retry_rate },
    { key: 'median', label: 'Median duration', kind: 'duration', sort: (row) => row.median_seconds },
    { key: 'time_lost', label: 'Time lost', kind: 'duration', sort: (row) => row.time_lost_seconds },
  ]
}

/** Time lost, most first: the order the server sends. */
export const timeLostFirst = { key: 'time_lost', direction: 'desc' } as const
