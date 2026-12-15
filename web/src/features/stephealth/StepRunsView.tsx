import { Link } from 'react-router-dom'
import type { StepBreakdownBy, StepRun, StepRunOutcome } from '../../api/types'
import { BarChart, Card, DataTable, ErrorState, Loading, PageHeader, RankList, Segmented, StatTile, Tag, formatDuration, relativeTime } from '../../ui'
import type { DataColumn } from '../../ui'
import { FlakyTag, SectionHeader } from './Parts'
import { duration, percent, plural, retryText } from './format'
import type { Navigation } from './StepHealthPage'
import { groupLabel } from './StepTypeView'
import { useStepRuns } from './queries'

/** How many of the newest runs the chart shows. */
const chartRuns = 20

const outcomeLabels: Record<StepRunOutcome, string> = {
  passed: 'Passed',
  passed_on_retry: 'Passed on retry',
  failed: 'Failed',
}

const outcomeColors: Record<StepRunOutcome, string> = {
  passed: 'var(--ok)',
  passed_on_retry: 'var(--wait)',
  failed: 'var(--bad)',
}

const outcomeSeries = (['passed', 'passed_on_retry', 'failed'] as const).map((key) => ({ key, label: outcomeLabels[key], color: outcomeColors[key] }))

const showOptions = [
  { value: 'all', label: 'All runs' },
  { value: 'problems', label: 'Failures and retries only' },
]

function RetryCell({ run }: { run: StepRun }) {
  const text = retryText[run.retry]
  if (run.retry_run_id === null) return <>{text}</>
  return (
    <>
      {text}
      <Link to={`/runs/${run.retry_run_id}`}>#{run.retry_run_id}</Link>
    </>
  )
}

/** What went wrong and what the next attempt did: the failure and the retry outcome of a failed run. */
function Detail({ run }: { run: StepRun }) {
  if (run.outcome === 'passed_on_retry') return <>Passed on try {run.try}</>
  if (run.outcome === 'passed') return null
  return (
    <>
      {run.failure !== '' && `${run.failure} · `}
      <RetryCell run={run} />
    </>
  )
}

/** Level 3: every run of one step type on one service (or job). */
export function StepRunsView({ nav, use, by, group, onlyProblems }: { nav: Navigation; use: string; by: StepBreakdownBy; group: string; onlyProblems: boolean }) {
  const query = useStepRuns(nav.scope, use, by, group)
  const name = groupLabel(group, by)
  const typeLink = nav.href({ use, by, group: null, show: null })
  const crumbs = (
    <>
      <Link to={nav.href({ use: null, by: null, group: null, show: null })}>Step health</Link>
      <span className="sh-crumb-sep" aria-hidden="true">
        ›
      </span>
      <Link to={typeLink}>{use}</Link>
      <span className="sh-crumb-sep" aria-hidden="true">
        ›
      </span>
      <span>
        {by} {name}
      </span>
    </>
  )
  const title = by === 'service' && group === '' ? `${use} (no service)` : `${use} on ${group}`
  const plain = <PageHeader title={title} crumbs={crumbs} actions={nav.filters} />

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

  const { summary, runs } = query.data
  const stale = query.isPlaceholderData
  const days = nav.scope.days
  const header = (
    <PageHeader
      title={
        <>
          {title}
          {summary.flaky && <FlakyTag />}
        </>
      }
      lead={`Every run of ${use} for ${by} ${name} in the last ${days} days, newest first.`}
      crumbs={crumbs}
      actions={nav.filters}
    />
  )
  if (summary.runs === 0) {
    return (
      <div className="sh-page">
        {header}
        <p className="sh-empty">No runs of this step in the period</p>
      </div>
    )
  }

  const passedRuns = summary.runs - summary.failed - summary.passed_on_retry
  const recent = runs.slice(0, chartRuns).reverse()
  const shown = onlyProblems ? runs.filter((run) => run.outcome !== 'passed') : runs
  const otherHeader = by === 'service' ? 'Job' : 'Service'
  const columns: DataColumn<StepRun>[] = [
    { key: 'run', header: 'Run', render: (run) => <Link to={`/runs/${run.run_id}`}>#{run.run_id}</Link> },
    { key: 'other', header: otherHeader, render: (run) => (by === 'service' ? run.job : run.service || 'no service') },
    { key: 'environment', header: 'Environment', render: (run) => run.environment },
    { key: 'when', header: 'When', render: (run) => <span title={run.at}>{relativeTime(run.at)}</span> },
    { key: 'duration', header: 'Duration', className: 'sh-right num', render: (run) => duration(run.duration_seconds) },
    { key: 'tries', header: 'Tries', className: 'sh-right num', render: (run) => run.try },
    {
      key: 'outcome',
      header: 'Outcome',
      render: (run) => <Tag className={`sh-pill sh-pill-${run.outcome}`}>{outcomeLabels[run.outcome]}</Tag>,
    },
    { key: 'detail', header: 'Failure · next attempt', render: (run) => <Detail run={run} /> },
  ]

  return (
    <div className="sh-page">
      {header}
      <div className={stale ? 'sh-body sh-stale' : 'sh-body'} aria-busy={stale}>
        <div className="sh-tiles">
          <StatTile label="Runs" value={summary.runs} comparison={`${days} days`} />
          <StatTile label="Failed" value={summary.failed} comparison={`${percent(summary.failed / summary.runs)} of runs`} />
          <StatTile label="Passed on retry" value={summary.passed_on_retry} comparison="Passed on a later try of the same run" />
          <StatTile
            label="Median duration"
            value={duration(summary.median_seconds)}
            comparison={summary.p90_seconds === null ? undefined : `p90 ${duration(summary.p90_seconds)}`}
          />
        </div>
        <div className="sh-charts">
          <section aria-label="Run durations">
            <Card className="sh-panel">
              <h2>Duration of the last {recent.length} runs</h2>
              <BarChart
                caption={`Duration of the last ${recent.length} runs`}
                days={recent.map((run) => {
                  const text = run.duration_seconds === null ? 'no duration' : duration(run.duration_seconds)
                  return {
                    label: `#${run.run_id}`,
                    // Several services of one job can run the same step in one run; the title is the chart's key.
                    title: `#${run.run_id} · ${by === 'job' ? `${run.service || 'no service'} · ` : ''}${run.step} · ${text} · ${outcomeLabels[run.outcome]}`,
                    values: [{ key: run.outcome, value: run.duration_seconds ?? 0 }],
                  }
                })}
                series={outcomeSeries}
                height={180}
                formatValue={(seconds) => formatDuration(Math.round(seconds) * 1000)}
                emptyText="No run has a recorded duration"
              />
            </Card>
          </section>
          <section aria-label="Outcomes">
            <Card className="sh-panel">
              <h2>Outcomes</h2>
              <p className="sh-sub">{plural(summary.runs, 'run')}</p>
              <RankList
                items={[
                  { key: 'passed', label: outcomeLabels.passed, value: passedRuns, color: outcomeColors.passed },
                  { key: 'passed_on_retry', label: outcomeLabels.passed_on_retry, value: summary.passed_on_retry, color: outcomeColors.passed_on_retry },
                  { key: 'failed', label: outcomeLabels.failed, value: summary.failed, color: outcomeColors.failed },
                ]}
                valueLabel={(count) => plural(count, 'run')}
                empty="No runs"
              />
            </Card>
          </section>
        </div>
        <Card flush>
          <SectionHeader title="Runs" count={shown.length}>
            <Segmented
              label="Show"
              options={showOptions}
              value={onlyProblems ? 'problems' : 'all'}
              onChange={(value) => nav.go({ show: value === 'problems' ? 'problems' : null }, true)}
            />
          </SectionHeader>
          <DataTable
            columns={columns}
            rows={shown}
            rowKey={(run) => `${run.run_id}-${run.service}-${run.step}-${run.at}`}
            label="Runs"
            minWidth={860}
            empty={<p className="sh-empty">No failures or retries in this period</p>}
          />
          {runs.length < summary.runs && <p className="sh-note">{`Showing the newest ${runs.length} of ${summary.runs} runs`}</p>}
        </Card>
      </div>
    </div>
  )
}
