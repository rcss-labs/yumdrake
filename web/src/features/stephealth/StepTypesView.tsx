import { useState } from 'react'
import { Link } from 'react-router-dom'
import type { StepTypeRow } from '../../api/types'
import { Card, DataTable, ErrorState, Loading, PageHeader, RankList, StatTile, formatDuration } from '../../ui'
import type { DataColumn } from '../../ui'
import { DailyChart, FlakyTag, RateCell, SectionHeader, Sparkline } from './Parts'
import { duration, medianAndP90, passedOnRetry, percent, plural, wholePercent } from './format'
import type { Navigation } from './StepHealthPage'
import { useStepTypes } from './queries'

type SortKey = 'use' | 'attempts' | 'failure_rate' | 'time_lost_seconds'
interface Sort {
  key: SortKey
  direction: 'asc' | 'desc'
}

const defaultSort: Sort = { key: 'time_lost_seconds', direction: 'desc' }

/** Ties keep the server's order (the caller sorts a copy). */
function compareRows(a: StepTypeRow, b: StepTypeRow, sort: Sort): number {
  const x = a[sort.key]
  const y = b[sort.key]
  const order = typeof x === 'string' && typeof y === 'string' ? x.localeCompare(y) : Number(x) - Number(y)
  return sort.direction === 'asc' ? order : -order
}

const lead = 'Which step types fail, which pass when run again with nothing changed, and how much time that costs.'

/** Level 1: one row per step type. */
export function StepTypesView({ nav }: { nav: Navigation }) {
  const [sort, setSort] = useState<Sort>(defaultSort)
  const query = useStepTypes(nav.scope)
  const header = <PageHeader title="Step health" lead={lead} actions={nav.filters} />

  if (query.isPending) {
    return (
      <div className="sh-page">
        {header}
        <Loading />
      </div>
    )
  }
  if (query.isError) {
    return (
      <div className="sh-page">
        {header}
        <ErrorState error={query.error} onRetry={() => void query.refetch()} />
      </div>
    )
  }

  const { types, daily } = query.data
  const stale = query.isPlaceholderData
  const open = (row: StepTypeRow) => nav.href({ use: row.use, by: row.services === 0 ? 'job' : 'service', group: null, show: null })

  function sortBy(key: SortKey) {
    setSort((current) =>
      current.key === key
        ? { key, direction: current.direction === 'asc' ? 'desc' : 'asc' }
        : { key, direction: key === 'use' ? 'asc' : 'desc' },
    )
  }

  function sortHeader(key: SortKey, text: string) {
    const sorted = sort.key === key
    const arrow = sorted ? (sort.direction === 'asc' ? ' ▲' : ' ▼') : ''
    const spoken = sorted ? (sort.direction === 'asc' ? ', sorted ascending' : ', sorted descending') : ''
    return (
      <button type="button" className="sh-sort" onClick={() => sortBy(key)}>
        {text}
        <span aria-hidden="true">{arrow}</span>
        {sorted && <span className="sh-sr">{spoken}</span>}
      </button>
    )
  }

  const columns: DataColumn<StepTypeRow>[] = [
    {
      key: 'use',
      header: sortHeader('use', 'Step type'),
      render: (row) => (
        <>
          <Link className="sh-open" to={open(row)}>
            {row.use}
          </Link>
          {row.flaky && <FlakyTag />}
        </>
      ),
    },
    {
      key: 'used_by',
      header: 'Used by',
      render: (row) => `${row.services === 0 ? 'no service' : plural(row.services, 'service')} · ${plural(row.jobs, 'job')}`,
    },
    { key: 'attempts', header: sortHeader('attempts', 'Attempts'), className: 'sh-right num', render: (row) => row.attempts.toLocaleString('en-US') },
    { key: 'failure_rate', header: sortHeader('failure_rate', 'Failure rate'), render: (row) => <RateCell rate={row.failure_rate} /> },
    {
      key: 'passed_on_retry',
      header: 'Passed on retry',
      className: 'sh-right num',
      render: (row) => passedOnRetry(row.pass_on_retry_rate, row.retried),
    },
    { key: 'duration', header: 'Median · p90', className: 'sh-right num', render: (row) => medianAndP90(row.median_seconds, row.p90_seconds) },
    {
      key: 'time_lost_seconds',
      header: sortHeader('time_lost_seconds', 'Time lost'),
      className: 'sh-right num',
      render: (row) => formatDuration(row.time_lost_seconds * 1000),
    },
    { key: 'spark', header: `Failures, ${daily.length}d`, render: (row) => <Sparkline days={row.daily} /> },
  ]

  const attempts = types.reduce((sum, row) => sum + row.attempts, 0)
  const failed = types.reduce((sum, row) => sum + row.failed_attempts, 0)
  const retried = types.reduce((sum, row) => sum + row.retried, 0)
  const passed = types.reduce((sum, row) => sum + row.passed_on_retry, 0)
  const lost = types.reduce((sum, row) => sum + row.time_lost_seconds, 0)
  const flaky = types.filter((row) => row.flaky).length
  const rows = [...types].sort((a, b) => compareRows(a, b, sort))
  const worst = types.filter((row) => row.time_lost_seconds > 0).slice(0, 6)

  return (
    <div className="sh-page">
      {header}
      <div className={stale ? 'sh-body sh-stale' : 'sh-body'} aria-busy={stale}>
        <div className="sh-tiles">
          <StatTile label="Step attempts" value={attempts.toLocaleString('en-US')} comparison={plural(types.length, 'step type')} />
          <StatTile
            label="Failure rate"
            value={attempts === 0 ? '—' : percent(failed / attempts)}
            comparison={`${plural(failed, 'failed attempt')}`}
          />
          <StatTile
            label="Flaky step types"
            value={flaky}
            comparison={retried > 0 ? `${wholePercent(passed / retried)} of retries passed unchanged` : 'No retries'}
          />
          <StatTile label="Time lost" value={duration(lost)} comparison="Failed attempts and their retries" />
        </div>
        <div className="sh-charts">
          <DailyChart days={daily} />
          <section aria-label="Where time is lost">
            <Card className="sh-panel">
              <h2>Where time is lost</h2>
              <p className="sh-sub">Top {worst.length === 1 ? 'step type' : `${worst.length} step types`}, by time lost</p>
              <RankList
                items={worst.map((row) => ({
                  key: row.use,
                  label: row.use,
                  value: row.time_lost_seconds,
                  href: open(row),
                  color: row.flaky ? 'var(--wait)' : 'var(--run)',
                }))}
                valueLabel={(seconds) => formatDuration(seconds * 1000)}
                empty="No time lost in this period"
              />
            </Card>
          </section>
        </div>
        <Card flush>
          <SectionHeader title="Step types" count={types.length}>
            <span className="sh-hint">Open a step type to see it per service or per job</span>
          </SectionHeader>
          <DataTable
            columns={columns}
            rows={rows}
            rowKey={(row) => row.use}
            label="Step types"
            minWidth={860}
            empty={<p className="sh-empty">No steps ran in this period</p>}
          />
        </Card>
      </div>
    </div>
  )
}
