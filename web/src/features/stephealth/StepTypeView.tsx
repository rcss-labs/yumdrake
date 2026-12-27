import { Link } from 'react-router-dom'
import type { StepBreakdownBy, StepGroupRow } from '../../api/types'
import { Card, DataTable, ErrorState, FilterBar, Loading, PageHeader, RankList, Segmented, StatTile, formatDuration, relativeTime, useListView } from '../../ui'
import type { DataColumn, ListField } from '../../ui'
import { DailyChart, FlakyTag, RateCell, SectionHeader } from './Parts'
import { duration, medianAndP90, passedOnRetry, percent, plural, wholePercent } from './format'
import type { Navigation } from './StepHealthPage'
import { statFields, timeLostFirst } from './listFields'
import { useStepBreakdown } from './queries'

const groupOptions = [
  { value: 'service', label: 'By service' },
  { value: 'job', label: 'By job' },
]

/** What a group is called on screen. */
export const groupLabel = (name: string, by: StepBreakdownBy) => (name === '' && by === 'service' ? 'no service' : name)

const groupFields = (kind: 'service' | 'job'): ListField<StepGroupRow>[] => [
  { key: 'name', label: kind === 'service' ? 'Service' : 'Job', sort: (row) => row.name },
  ...statFields<StepGroupRow>(),
  { key: 'last_failure', label: 'Last failure', kind: 'time', time: (row) => row.last_failure_at, sort: (row) => row.last_failure_at },
]

/** Level 2: one step type, by service or by job. */
export function StepTypeView({ nav, use, by }: { nav: Navigation; use: string; by: StepBreakdownBy }) {
  const query = useStepBreakdown(nav.scope, use, by)
  const list = useListView({ fields: groupFields(by), defaultSort: timeLostFirst, prefix: 'groups-', text: (row) => groupLabel(row.name, by) })
  const crumbs = (
    <>
      <Link to={nav.href({ use: null, by: null, group: null, show: null })}>Step health</Link>
      <span className="sh-crumb-sep" aria-hidden="true">
        ›
      </span>
      <span>{use}</span>
    </>
  )
  const plain = <PageHeader title={use} crumbs={crumbs} actions={nav.filters} />

  if (query.isPending) {
    return (
      <div className="sh-page">
        {plain}
        <Loading />
      </div>
    )
  }
  if (query.isError) {
    return (
      <div className="sh-page">
        {plain}
        <ErrorState error={query.error} onRetry={() => void query.refetch()} />
      </div>
    )
  }

  const { summary, groups } = query.data
  const stale = query.isPlaceholderData
  const kind = by === 'service' ? 'service' : 'job'
  const header = (
    <PageHeader
      title={
        <>
          {use}
          {summary.flaky && <FlakyTag />}
        </>
      }
      lead={`Used by ${summary.services === 0 ? 'no service' : plural(summary.services, 'service')} in ${plural(summary.jobs, 'job')}. Open a ${kind} to see its runs.`}
      crumbs={crumbs}
      actions={nav.filters}
    />
  )
  if (summary.attempts === 0 && groups.length === 0) {
    return (
      <div className="sh-page">
        {plain}
        <p className="sh-empty">This step type did not run in this period</p>
      </div>
    )
  }

  const open = (row: StepGroupRow) => nav.href({ use, by, group: row.name, show: null })
  const days = summary.daily.length
  const columns: DataColumn<StepGroupRow>[] = [
    {
      key: 'name',
      sortKey: 'name',
      header: by === 'service' ? 'Service' : 'Job',
      render: (row) => (
        <Link className="sh-open" to={open(row)}>
          {groupLabel(row.name, by)}
        </Link>
      ),
    },
    { key: 'attempts', header: 'Attempts', sortKey: 'attempts', className: 'sh-right num', render: (row) => row.attempts.toLocaleString('en-US') },
    { key: 'failure_rate', header: 'Failure rate', sortKey: 'failure_rate', render: (row) => <RateCell rate={row.failure_rate} /> },
    { key: 'passed_on_retry', header: 'Passed on retry', sortKey: 'passed_on_retry', className: 'sh-right num', render: (row) => passedOnRetry(row.pass_on_retry_rate, row.retried) },
    { key: 'duration', header: 'Median · p90', sortKey: 'median', className: 'sh-right num', render: (row) => medianAndP90(row.median_seconds, row.p90_seconds) },
    { key: 'lost', header: 'Time lost', sortKey: 'time_lost', className: 'sh-right num', render: (row) => formatDuration(row.time_lost_seconds * 1000) },
    {
      key: 'last_failure',
      header: 'Last failure',
      sortKey: 'last_failure',
      render: (row) => (row.last_failure_at === null ? '—' : <span title={row.last_failure_at}>{relativeTime(row.last_failure_at)}</span>),
    },
  ]
  const shown = list.apply(groups)
  const worst = groups.filter((row) => row.time_lost_seconds > 0).slice(0, 6)

  return (
    <div className="sh-page">
      {header}
      <div className={stale ? 'sh-body sh-stale' : 'sh-body'} aria-busy={stale}>
        <div className="sh-tiles">
          <StatTile label="Attempts" value={summary.attempts.toLocaleString('en-US')} comparison={`${days} days`} />
          <StatTile label="Failure rate" value={percent(summary.failure_rate)} comparison={plural(summary.failed_attempts, 'failed attempt')} />
          <StatTile
            label="Passed on retry"
            value={summary.pass_on_retry_rate === null ? '—' : wholePercent(summary.pass_on_retry_rate)}
            comparison={
              summary.retried > 0
                ? `${summary.passed_on_retry} of ${summary.retried} ${summary.retried === 1 ? 'retry' : 'retries'}, nothing changed`
                : 'Nothing was retried'
            }
          />
          <StatTile
            label="Median · p90"
            value={duration(summary.median_seconds)}
            comparison={summary.p90_seconds === null ? undefined : `p90 ${duration(summary.p90_seconds)}`}
          />
          <StatTile label="Time lost" value={duration(summary.time_lost_seconds)} comparison="Failed attempts and their retries" />
        </div>
        <div className="sh-charts">
          <DailyChart days={summary.daily} />
          <section aria-label={`Time lost by ${kind}`}>
            <Card className="sh-panel">
              <h2>Time lost by {kind}</h2>
              <p className="sh-sub">
                {groups.length > worst.length && worst.length > 0 ? `Top ${worst.length} of ${groups.length}` : plural(groups.length, kind)}
              </p>
              <RankList
                items={worst.map((row) => ({
                  key: row.name,
                  label: groupLabel(row.name, by),
                  value: row.time_lost_seconds,
                  href: open(row),
                  color: 'var(--run)',
                }))}
                valueLabel={(seconds) => formatDuration(seconds * 1000)}
                empty="No time lost in this period"
              />
            </Card>
          </section>
        </div>
        <Card flush>
          <SectionHeader title={`${use} by ${kind}`} count={groups.length}>
            <Segmented label="Group by" options={groupOptions} value={by} onChange={(value) => nav.go({ by: value as StepBreakdownBy, group: null, show: null })} />
          </SectionHeader>
          {(groups.length > 0 || list.filtered) && (
            <div className="sh-bar">
              <FilterBar list={list} rows={groups} shown={shown.length} noun={[kind, `${kind}s`]} searchLabel={`Search ${kind}s`} />
            </div>
          )}
          <DataTable
            sorting={list.sorting}
            columns={columns}
            rows={shown}
            rowKey={(row) => row.name}
            label={`${use} by ${kind}`}
            minWidth={760}
            empty={<p className="sh-empty">{list.filtered ? `No ${kind} matches the filters` : 'No runs in this period'}</p>}
          />
        </Card>
      </div>
    </div>
  )
}
