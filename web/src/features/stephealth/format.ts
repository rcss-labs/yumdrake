import type { StepDay, StepRetryOutcome } from '../../api/types'
import type { BarChartDay } from '../../ui'
import { formatDuration } from '../../ui'

export const plural = (count: number, unit: string) => `${count} ${unit}${count === 1 ? '' : 's'}`

/** "20.0%" from 0.2. */
export const percent = (rate: number) => `${(rate * 100).toFixed(1)}%`

/** "83%" from 0.83: whole percent, for a share of retries. */
export const wholePercent = (rate: number) => `${Math.round(rate * 100)}%`

export const duration = (seconds: number | null) => (seconds === null ? '—' : formatDuration(seconds * 1000))

export const medianAndP90 = (median: number | null, p90: number | null) =>
  median === null || p90 === null ? '—' : `${duration(median)} · ${duration(p90)}`

/** "83% of 6", or a dash when nothing was retried. */
export const passedOnRetry = (rate: number | null, retried: number) => (rate === null ? '—' : `${wholePercent(rate)} of ${retried}`)

/** "28 Nov" and "28 November 2026" from "2026-11-28", read as that calendar day in any time zone. */
function dayLabels(date: string): { label: string; title: string } {
  const parsed = new Date(`${date}T00:00:00Z`)
  if (Number.isNaN(parsed.getTime())) return { label: date, title: date }
  const format = (options: Intl.DateTimeFormatOptions) => parsed.toLocaleDateString('en-GB', { ...options, timeZone: 'UTC' })
  return { label: format({ day: 'numeric', month: 'short' }), title: format({ day: 'numeric', month: 'long', year: 'numeric' }) }
}

/** The days of a failures-per-day chart. */
export function chartDays(days: StepDay[]): BarChartDay[] {
  return days.map((day) => ({
    ...dayLabels(day.date),
    values: [
      { key: 'failed', value: day.failed },
      { key: 'passed_on_retry', value: day.passed_on_retry },
    ],
  }))
}

export const failureSeries = [
  { key: 'failed', label: 'Failed', color: 'var(--bad)' },
  { key: 'passed_on_retry', label: 'Passed on retry', color: 'var(--wait)' },
]

/** The text before the run link of each retry outcome. Outcomes without a next run have no link. */
export const retryText: Record<StepRetryOutcome, string> = {
  '': 'No re-run yet',
  passed_in_run: 'Passed in the same run',
  passed: 'Passed on re-run ',
  failed_again: 'Failed again in ',
  changed: 'Re-run after a change: ',
}
