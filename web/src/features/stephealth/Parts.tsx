import type { ReactNode } from 'react'
import type { StepDay } from '../../api/types'
import { BarChart, Card, Tag } from '../../ui'
import { chartDays, failureSeries, percent } from './format'

/** Failed attempts per day, stacked: those that passed on a retry on top of those that did not. */
export function DailyChart({ days }: { days: StepDay[] }) {
  return (
    <section aria-label="Failures per day">
      <Card className="sh-panel">
        <h2>Failures per day</h2>
        <BarChart caption="Failures per day" days={chartDays(days)} series={failureSeries} height={180} emptyText="No failures in this period" />
      </Card>
    </section>
  )
}

export function FlakyTag() {
  return <Tag className="sh-flaky" title="Failed, then passed when run again with nothing changed">Flaky</Tag>
}

/** The failure rate as a number with a small bar, red from 5% and amber from 2%. */
export function RateCell({ rate }: { rate: number }) {
  const tone = rate >= 0.05 ? 'bad' : rate >= 0.02 ? 'wait' : 'ok'
  return (
    <span className="sh-rate">
      <span className="num">{percent(rate)}</span>
      <span className="sh-rate-bar" aria-hidden="true">
        <span className={`sh-rate-${tone}`} style={{ width: `${Math.min(100, (rate / 0.08) * 100)}%` }} />
      </span>
    </span>
  )
}

/** A tiny bar chart of the failed attempts of each day; its label is the text equivalent. */
export function Sparkline({ days }: { days: StepDay[] }) {
  const totals = days.map((day) => day.failed + day.passed_on_retry)
  const total = totals.reduce((sum, value) => sum + value, 0)
  const largest = Math.max(1, ...totals)
  return (
    <span className="sh-spark" role="img" aria-label={`${total} ${total === 1 ? 'failure' : 'failures'} over ${days.length} days`}>
      {days.map((day, index) => {
        const value = totals[index]!
        const tone = value === 0 ? 'none' : day.failed > 0 ? 'bad' : 'wait'
        return <span key={day.date} className={`sh-spark-${tone}`} style={{ height: value === 0 ? 2 : Math.max(3, Math.round((value / largest) * 22)) }} />
      })}
    </span>
  )
}

export function SectionHeader({ title, count, children }: { title: string; count?: number; children?: ReactNode }) {
  return (
    <div className="sh-section-head">
      <h2>
        {title}
        {count !== undefined && <span className="sh-count"> · {count}</span>}
      </h2>
      {children}
    </div>
  )
}
