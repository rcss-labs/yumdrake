import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import type { RunState, RunSummary } from '../../api/types'
import { Card, DataTable, ErrorState, Loading, Tag, Time, applyListView, formatDuration, statusRank, toggleSort } from '../../ui'
import type { DataColumn, DataTableProps, ListField, ListSort } from '../../ui'
import { jobAddress } from '../jobs/folderPaths'
import { RunStatusPill } from '../runs/RunStatusPill'
import { attentionWindowMs, endedAt, startedOrCreated, useFinishedRuns, useRecentRuns, useRunningRuns, type OverviewFilter } from './queries'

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

/**
 * A table whose headers sort the rows it was given. The choice stays in the page, not the address, because these
 * tables refresh every few seconds and the bar above them filters them all. The order stays as it is until a header is clicked.
 */
function SortableTable({ fields, ...table }: Omit<DataTableProps<RunSummary>, 'sorting'> & { fields: ListField<RunSummary>[] }) {
  const [sort, setSort] = useState<ListSort>({ key: '', direction: 'asc' })
  const rows = applyListView(table.rows, fields, { q: '', filters: {}, sort })
  return <DataTable {...table} rows={rows} sorting={{ sort, onSort: (key) => setSort(toggleSort(fields, sort, key)) }} />
}

const stateField: ListField<RunSummary> = { key: 'state', label: 'State', kind: 'status', sort: (run) => statusRank(run.state) }
const jobField: ListField<RunSummary> = { key: 'job', label: 'Job', sort: jobName }
const environmentField: ListField<RunSummary> = { key: 'environment', label: 'Environment', sort: (run) => run.environment }
const labelField: ListField<RunSummary> = { key: 'label', label: 'Label', sort: (run) => run.label }

const attentionFields: ListField<RunSummary>[] = [
  stateField,
  jobField,
  environmentField,
  labelField,
  { key: 'what', label: 'What happened', sort: whatHappened },
  { key: 'when', label: 'When', kind: 'time', sort: endedAt },
]

const historyFields: ListField<RunSummary>[] = [stateField, jobField, environmentField, labelField, { key: 'when', label: 'When', kind: 'time', sort: startedOrCreated }]

const runningFields = (now: number): ListField<RunSummary>[] => [
  environmentField,
  labelField,
  jobField,
  { key: 'time', label: 'Running for', kind: 'duration', sort: (run) => (run.started_at ? ageOf(run.started_at, now) : null) },
]

/** Stretched link: the whole table row is one click target and one tab stop. */
function RowLink({ run, children }: { run: RunSummary; children: string }) {
  return (
    <Link to={jobAddress(run.job_id)} className="ov-rowlink" aria-label={`${children} in ${run.environment}`}>
      {children}
    </Link>
  )
}

const runningColumns = (now: number): DataColumn<RunSummary>[] => [
  { key: 'environment', header: 'Environment', sortKey: 'environment', className: 'ov-nowrap', render: (run) => <span className="mono">{run.environment}</span> },
  { key: 'label', header: 'Label', sortKey: 'label', render: (run) => (run.label ? <Tag>{run.label}</Tag> : null) },
  { key: 'job', header: 'Job', sortKey: 'job', render: (run) => <RowLink run={run}>{jobName(run)}</RowLink> },
  {
    key: 'time',
    header: 'Running for',
    sortKey: 'time',
    className: 'ov-nowrap',
    render: (run) => (run.started_at ? formatDuration(ageOf(run.started_at, now)) : '—'),
  },
]

const attentionColumns: DataColumn<RunSummary>[] = [
  {
    key: 'state',
    header: 'State',
    sortKey: 'state',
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
  { key: 'job', header: 'Job', sortKey: 'job', render: (run) => <RowLink run={run}>{jobName(run)}</RowLink> },
  { key: 'environment', header: 'Environment', sortKey: 'environment', className: 'ov-nowrap', render: (run) => <span className="mono">{run.environment}</span> },
  { key: 'label', header: 'Label', sortKey: 'label', render: (run) => (run.label ? <Tag>{run.label}</Tag> : null) },
  { key: 'what', header: 'What happened', sortKey: 'what', render: whatHappened },
  { key: 'when', header: 'When', sortKey: 'when', className: 'ov-nowrap', render: (run) => <Time iso={endedAt(run)} /> },
]

const historyColumns: DataColumn<RunSummary>[] = [
  attentionColumns[0]!,
  attentionColumns[1]!,
  attentionColumns[2]!,
  attentionColumns[3]!,
  { key: 'when', header: 'When', sortKey: 'when', className: 'ov-nowrap', render: (run) => <Time iso={startedOrCreated(run)} /> },
]

export function JobHistory({ filter }: { filter: OverviewFilter }) {
  const query = useRecentRuns(filter)
  return (
    <Card flush className="ov-panel">
      <h2 className="ov-flush-title">Job history</h2>
      {query.isPending ? (
        <Loading />
      ) : query.isError ? (
        <ErrorState error={query.error} onRetry={() => void query.refetch()} />
      ) : (
        <SortableTable
          fields={historyFields}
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

export function RunningNow({ filter }: { filter: OverviewFilter }) {
  const now = useNow()
  const query = useRunningRuns(filter)
  const rows = (query.data ?? [])
    .filter((run) => run.state === 'running' || run.state === 'cancelling')
    .sort((a, b) => Date.parse(b.started_at ?? b.created_at) - Date.parse(a.started_at ?? a.created_at))
  return (
    <Card flush className="ov-panel">
      <h2 className="ov-flush-title">Running now</h2>
      {query.isPending ? (
        <Loading />
      ) : query.isError ? (
        <ErrorState error={query.error} onRetry={() => void query.refetch()} />
      ) : (
        <SortableTable
          fields={runningFields(now)}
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

export function NeedsAttention({ filter }: { filter: OverviewFilter }) {
  const now = useNow()
  const query = useFinishedRuns(filter)
  // The people, labels and status are applied after the rule that a later success clears a failure, which needs the successes they would hide.
  const rows = needsAttention(query.data ?? [], now)
    .filter((run) => filter.people.length === 0 || filter.people.includes(run.requested_by))
    .filter((run) => filter.labels.length === 0 || filter.labels.includes(run.label))
    .filter((run) => filter.states.length === 0 || filter.states.includes(run.state))
  return (
    <Card flush className="ov-panel">
      <h2 className="ov-flush-title">Needs attention</h2>
      {query.isPending ? (
        <Loading />
      ) : query.isError ? (
        <ErrorState error={query.error} onRetry={() => void query.refetch()} />
      ) : (
        <SortableTable
          fields={attentionFields}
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
