import { Link } from 'react-router-dom'
import type { StepTypeRow } from '../../api/types'
import { Card, DataTable, ErrorState, FilterBar, Loading, PageHeader, RankList, StatTile, formatDuration, useListView } from '../../ui'
import type { DataColumn, ListField } from '../../ui'
import { DailyChart, FlakyTag, RateCell, SectionHeader, Sparkline } from './Parts'
import { duration, medianAndP90, passedOnRetry, percent, plural, wholePercent } from './format'
import type { Navigation } from './StepHealthPage'
import { statFields, timeLostFirst } from './listFields'
import { useStepTypes } from './queries'

const fields: ListField<StepTypeRow>[] = [
  { key: 'use', label: 'Step type', sort: (row) => row.use },
  ...statFields<StepTypeRow>(),
]

const lead = 'Which step types fail, which pass when run again with nothing changed, and how much time that costs.'

/** Level 1: one row per step type. */
export function StepTypesView({ nav }: { nav: Navigation }) {
  const list = useListView({ fields, defaultSort: timeLostFirst, prefix: 'types-', text: (row) => row.use })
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

  const columns: DataColumn<StepTypeRow>[] = [
    {
      key: 'use',
      header: 'Step type',
      sortKey: 'use',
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
    { key: 'attempts', header: 'Attempts',
      sortKey: 'attempts', className: 'sh-right num', render: (row) => row.attempts.toLocaleString('en-US') },
    { key: 'failure_rate', header: 'Failure rate',
      sortKey: 'failure_rate', render: (row) => <RateCell rate={row.failure_rate} /> },
    {
      key: 'passed_on_retry',
      header: 'Passed on retry',
      sortKey: 'passed_on_retry',
      className: 'sh-right num',
      render: (row) => passedOnRetry(row.pass_on_retry_rate, row.retried),
    },
    { key: 'duration', header: 'Median · p90', sortKey: 'median', className: 'sh-right num', render: (row) => medianAndP90(row.median_seconds, row.p90_seconds) },
    {
      key: 'time_lost_seconds',
      header: 'Time lost',
      sortKey: 'time_lost',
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
  const rows = list.apply(types)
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
          {(types.length > 0 || list.filtered) && (
            <div className="sh-bar">
              <FilterBar list={list} rows={types} shown={rows.length} noun={['step type', 'step types']} searchLabel="Search step types" />
            </div>
          )}
          <DataTable
            sorting={list.sorting}
            columns={columns}
            rows={rows}
            rowKey={(row) => row.use}
            label="Step types"
            minWidth={860}
            empty={<p className="sh-empty">{list.filtered ? 'No step type matches the filters' : 'No steps ran in this period'}</p>}
          />
        </Card>
      </div>
    </div>
  )
}
