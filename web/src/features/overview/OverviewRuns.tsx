import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import type { RunState, RunSummary } from '../../api/types'
import { Card, DataTable, ErrorState, Loading, Tag, Time, formatDuration } from '../../ui'
import type { DataColumn } from '../../ui'
import { jobAddress } from '../jobs/folderPaths'
import { RunStatusPill } from '../runs/RunStatusPill'
import { attentionWindowMs, endedAt, startedOrCreated, useFinishedRuns, useRecentRuns, useRunningRuns } from './queries'

const badStates: RunState[] = ['failed', 'partially_succeeded', 'cancelled', 'needs_reconciliation']

/** The clock, re-read every second so running times tick and old rows drop off without a reload. */
function useNow(): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(timer)
  }, [])
  return now
}

const jobName = (run: RunSummary) => run.job_name || run.job_id

/** Milliseconds since `iso`, never negative (the server's clock may be a little ahead of ours). */
const ageOf = (iso: string, now: number) => Math.max(0, now - Date.parse(iso))

/** Runs that ended badly in the last 30 minutes and were not followed by a success of the same job in the same environment. */
export function needsAttention(runs: RunSummary[], now: number): RunSummary[] {
  const succeeded = runs.filter((run) => run.state === 'succeeded')
  return runs
    .filter((run) => badStates.includes(run.state))
    .filter((run) => ageOf(endedAt(run), now) <= attentionWindowMs)
    .filter((run) => !succeeded.some((later) => later.id > run.id && later.job_source_id === run.job_source_id && later.environment === run.environment))
    .sort((a, b) => Date.parse(endedAt(b)) - Date.parse(endedAt(a)))
}

function whatHappened(run: RunSummary): string {
  if (run.state === 'needs_reconciliation') return 'Outcome not confirmed'
  if (run.state === 'cancelled') return run.end_reason ? `Cancelled: ${run.end_reason}` : 'Cancelled'
  const failures = run.summary.failures
  if (failures.length === 0) return run.end_reason
  return failures.map((failure) => [failure.service, failure.short].filter(Boolean).join(' ')).join('; ')
}

const inLabel = (label: string) => (run: RunSummary) => label === '' || run.label === label

/** Stretched link: the whole table row is one click target and one tab stop. */
function RowLink({ run, children }: { run: RunSummary; children: string }) {
  return (
    <Link to={jobAddress(run.job_id)} className="ov-rowlink" aria-label={`${children} in ${run.environment}`}>
      {children}
    </Link>
  )
}

const runningColumns = (now: number): DataColumn<RunSummary>[] => [
  { key: 'environment', header: 'Environment', className: 'ov-nowrap', render: (run) => <span className="mono">{run.environment}</span> },
  { key: 'label', header: 'Label', render: (run) => (run.label ? <Tag>{run.label}</Tag> : null) },
  { key: 'job', header: 'Job', render: (run) => <RowLink run={run}>{jobName(run)}</RowLink> },
  {
    key: 'time',
    header: 'Running for',
    className: 'ov-nowrap',
    render: (run) => (run.started_at ? formatDuration(ageOf(run.started_at, now)) : '—'),
  },
]

const attentionColumns: DataColumn<RunSummary>[] = [
  {
    key: 'state',
    header: 'State',
    className: 'ov-nowrap',
    render: (run) => (
      <span className="ov-state">
        <RunStatusPill run={run} />
        <Link to={`/runs/${run.id}`} className="ov-runlink">
          #{run.id}
        </Link>
      </span>
    ),
  },
  { key: 'job', header: 'Job', render: (run) => <RowLink run={run}>{jobName(run)}</RowLink> },
  { key: 'environment', header: 'Environment', className: 'ov-nowrap', render: (run) => <span className="mono">{run.environment}</span> },
  { key: 'label', header: 'Label', render: (run) => (run.label ? <Tag>{run.label}</Tag> : null) },
  { key: 'what', header: 'What happened', render: whatHappened },
  { key: 'when', header: 'When', className: 'ov-nowrap', render: (run) => <Time iso={endedAt(run)} /> },
]

const historyColumns: DataColumn<RunSummary>[] = [
  attentionColumns[0]!,
  attentionColumns[1]!,
  attentionColumns[2]!,
  attentionColumns[3]!,
  { key: 'when', header: 'When', className: 'ov-nowrap', render: (run) => <Time iso={startedOrCreated(run)} /> },
]

export function JobHistory({ label }: { label: string }) {
  const query = useRecentRuns(label)
  return (
    <Card flush className="ov-panel">
      <h2 className="ov-flush-title">Job history</h2>
      {query.isPending ? (
        <Loading />
      ) : query.isError ? (
        <ErrorState error={query.error} onRetry={() => void query.refetch()} />
      ) : (
        <DataTable
          className="ov-panel-body ov-rowlinks"
          label="Job history"
          columns={historyColumns}
          rows={query.data}
          rowKey={(run) => run.id}
          minWidth={520}
          empty={<p className="ov-empty">No runs yet</p>}
        />
      )}
    </Card>
  )
}

export function RunningNow({ label }: { label: string }) {
  const now = useNow()
  const query = useRunningRuns()
  const rows = (query.data ?? [])
    .filter((run) => run.state === 'running' || run.state === 'cancelling')
    .filter(inLabel(label))
    .sort((a, b) => Date.parse(b.started_at ?? b.created_at) - Date.parse(a.started_at ?? a.created_at))
  return (
    <Card flush className="ov-panel">
      <h2 className="ov-flush-title">Running now</h2>
      {query.isPending ? (
        <Loading />
      ) : query.isError ? (
        <ErrorState error={query.error} onRetry={() => void query.refetch()} />
      ) : (
        <DataTable
          className="ov-panel-body ov-rowlinks"
          label="Running now"
          columns={runningColumns(now)}
          rows={rows}
          rowKey={(run) => run.id}
          minWidth={420}
          empty={<p className="ov-empty">Nothing is running right now</p>}
        />
      )}
    </Card>
  )
}

export function NeedsAttention({ label }: { label: string }) {
  const now = useNow()
  const query = useFinishedRuns()
  const rows = needsAttention(query.data ?? [], now).filter(inLabel(label))
  return (
    <Card flush className="ov-panel">
      <h2 className="ov-flush-title">Needs attention</h2>
      {query.isPending ? (
        <Loading />
      ) : query.isError ? (
        <ErrorState error={query.error} onRetry={() => void query.refetch()} />
      ) : (
        <DataTable
          className="ov-panel-body ov-rowlinks"
          label="Needs attention"
          columns={attentionColumns}
          rows={rows}
          rowKey={(run) => run.id}
          minWidth={640}
          empty={<p className="ov-empty">Nothing needs attention</p>}
        />
      )}
    </Card>
  )
}
