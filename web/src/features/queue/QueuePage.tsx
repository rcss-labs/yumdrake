import { useMemo } from 'react'
import { Link } from 'react-router-dom'
import type { QueueLock, QueueRun, QueueView } from '../../api/types'
import { useAssistantPage } from '../assistant/context'
import {
  Card,
  DataTable,
  ErrorState,
  FilterBar,
  Loading,
  Note,
  PageHeader,
  StatusPill,
  Time,
  formatDuration,
  statusLabel,
  statusRank,
  useListView,
  usualOrder,
  usualSort,
  type DataColumn,
  type ListField,
} from '../../ui'
import { durationWords, plural } from './format'
import { RefreshNote } from './RefreshNote'
import { useQueue } from './queries'
import './queue.css'

const resourceWidth = 48

/** Cuts a long value in the middle so both its start and end stay readable. */
function shortenMiddle(value: string, width: number): string {
  if (value.length <= width) return value
  const keep = width - 1
  const head = Math.ceil(keep / 2)
  return `${value.slice(0, head)}…${value.slice(value.length - (keep - head))}`
}

function RunLink({ id }: { id: number }) {
  return <Link to={`/runs/${id}`}>#{id}</Link>
}

function WaitsFor({ run }: { run: QueueRun }) {
  if (run.blocked_by_run_id !== null) {
    return (
      <>
        Waiting for run <RunLink id={run.blocked_by_run_id} />
      </>
    )
  }
  if (run.wait_reason === '') return <span className="queue-muted">Nothing</span>
  return <>{run.wait_reason.charAt(0).toUpperCase() + run.wait_reason.slice(1)}</>
}

/** A run or a lock in the shape both tables share, so that one bar filters and sorts both. A lock takes its job, environment and state from the run that holds it. */
interface QueueRow {
  runId: number
  job: string
  environment: string
  state: QueueRun['state'] | ''
  since: string
  resource: string
  run?: QueueRun
  lock?: QueueLock
}

const jobName = (run: QueueRun) => run.job_name || `Job ${run.job_id}`

const queueFields: ListField<QueueRow>[] = [
  { key: 'run', label: 'Run', kind: 'number', sort: (row) => row.runId },
  {
    key: 'job',
    label: 'Job',
    values: (row) => row.job,
    sort: (row) => row.job,
  },
  {
    key: 'environment',
    label: 'Environment',
    values: (row) => row.environment,
    sort: (row) => row.environment,
  },
  {
    key: 'state',
    label: 'State',
    kind: 'status',
    values: (row) => row.state,
    valueLabel: (state) => statusLabel(state as QueueRun['state']),
    sort: (row) => (row.state === '' ? null : statusRank(row.state)),
  },
  { key: 'waited', label: 'Waited', kind: 'duration', sort: (row) => row.run?.waited_seconds ?? null },
  {
    key: 'since',
    label: 'Waiting or held since',
    kind: 'time',
    sort: (row) => row.since,
  },
  { key: 'resource', label: 'Resource', sort: (row) => row.resource || null },
]

const runColumns: DataColumn<QueueRow>[] = [
  {
    key: 'run',
    header: 'Run',
    sortKey: 'run',
    render: (row) => <RunLink id={row.runId} />,
  },
  { key: 'job', header: 'Job', sortKey: 'job', render: (row) => row.job },
  {
    key: 'environment',
    header: 'Environment',
    sortKey: 'environment',
    render: (row) => <span className="mono">{row.environment}</span>,
  },
  {
    key: 'state',
    header: 'State',
    sortKey: 'state',
    render: (row) => <StatusPill status={row.run!.state} />,
  },
  {
    key: 'waits',
    header: 'Waits for',
    render: (row) => <WaitsFor run={row.run!} />,
  },
  {
    key: 'waited',
    header: 'Waited',
    sortKey: 'waited',
    render: (row) => formatDuration(row.run!.waited_seconds * 1000),
  },
]

const lockColumns: DataColumn<QueueRow>[] = [
  {
    key: 'resource',
    header: 'Resource',
    sortKey: 'resource',
    render: (row) => (
      <span className="mono queue-resource" title={row.resource}>
        {shortenMiddle(row.resource, resourceWidth)}
      </span>
    ),
  },
  {
    key: 'run',
    header: 'Held by',
    sortKey: 'run',
    render: (row) => <RunLink id={row.runId} />,
  },
  {
    key: 'since',
    header: 'Since',
    sortKey: 'since',
    render: (row) => <Time iso={row.lock!.acquired_at} />,
  },
]

function Capacity({ queue }: { queue: QueueView }) {
  if (queue.runners.length === 0) {
    return (
      <Note tone="error" className="queue-stale">
        No runner has reported for {durationWords(queue.runner_gone_after_seconds)}. Queued runs will not start until one does.
      </Note>
    )
  }
  const slots = queue.runners.reduce((sum, runner) => sum + runner.concurrency, 0)
  const busy = queue.runners.reduce((sum, runner) => sum + runner.busy, 0)
  return (
    <p className="queue-capacity">
      {plural(queue.runners.length, 'runner')}, {busy} of {slots} slots busy
    </p>
  )
}

/** `asOf` is when the numbers were fetched, so the wait is measured against that moment. */
function Backlog({ queue, asOf }: { queue: QueueView; asOf: number }) {
  if (queue.queued_legs === 0 || queue.oldest_queued_at === null) return <p className="queue-backlog">No legs queued</p>
  const waited = Math.max(0, asOf - Date.parse(queue.oldest_queued_at))
  return (
    <p className="queue-backlog">
      {plural(queue.queued_legs, 'leg')} queued, oldest waiting {formatDuration(waited)}
    </p>
  )
}

export function QueuePage() {
  useAssistantPage({ page: 'queue' })
  const query = useQueue()
  const queue = query.data
  // The rows are rebuilt on every refresh; the choices live in the address, so they survive it.
  const { runRows, lockRows, fields } = useMemo(() => {
    const runs = queue?.runs ?? []
    const byId = new Map(runs.map((run) => [run.id, run]))
    const runRows = runs.map((run): QueueRow => ({
        runId: run.id,
        job: jobName(run),
        environment: run.environment,
        state: run.state,
        since: run.waiting_since,
        resource: '',
        run,
      }))
    const lockRows = (queue?.locks ?? []).map((lock): QueueRow => {
        const holder = byId.get(lock.run_id)
        return {
          runId: lock.run_id,
          job: holder ? jobName(holder) : '',
          environment: holder?.environment ?? '',
          state: holder?.state ?? '',
          since: lock.acquired_at,
          resource: lock.resource,
          lock,
        }
      })
    return { runRows, lockRows, fields: [usualOrder([...runRows, ...lockRows]), ...queueFields] }
  }, [queue])
  const list = useListView({
    fields,
    defaultSort: usualSort,
    text: (row) => `#${row.runId} ${row.resource}`,
  })
  const header = <PageHeader title="Queue" lead="Runs that are active or waiting, and the locks they hold. Refreshed every 5 seconds." />
  if (query.isPending) {
    return (
      <>
        {header}
        <Loading />
      </>
    )
  }
  if (queue === undefined) {
    return (
      <>
        {header}
        <ErrorState error={query.error!} onRetry={() => void query.refetch()} />
      </>
    )
  }
  const shownRuns = list.apply(runRows)
  const shownLocks = list.apply(lockRows)
  return (
    <>
      {header}
      <RefreshNote failed={query.isError} fetchedAt={query.dataUpdatedAt} />
      <Capacity queue={queue} />
      <Backlog queue={queue} asOf={query.dataUpdatedAt} />
      {(runRows.length + lockRows.length > 0 || list.filtered) && (
        <FilterBar
          list={list}
          rows={[...runRows, ...lockRows]}
          shown={shownRuns.length + shownLocks.length}
          noun={['entry', 'entries']}
          searchLabel="Search runs and locks"
        />
      )}
      <section className="queue-section" aria-label="Runs">
        <Card flush>
          <DataTable
            label="Active and waiting runs"
            columns={runColumns}
            sorting={list.sorting}
            rows={shownRuns}
            rowKey={(row) => row.runId}
            empty={<p className="queue-empty">{list.filtered && runRows.length > 0 ? 'No runs match the filters' : 'No active or waiting runs'}</p>}
          />
        </Card>
      </section>
      <section className="queue-section" aria-label="Held locks">
        <Card flush>
          <DataTable
            label="Locks"
            columns={lockColumns}
            sorting={list.sorting}
            rows={shownLocks}
            rowKey={(row) => row.resource}
            empty={<p className="queue-empty">{list.filtered && lockRows.length > 0 ? 'No locks match the filters' : 'No locks are held'}</p>}
          />
        </Card>
      </section>
    </>
  )
}
