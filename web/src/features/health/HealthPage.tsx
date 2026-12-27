import type { ReactNode } from 'react'
import type { ConnectionHealth, RunnerInfo, SyncJobStatus, SystemHealth } from '../../api/types'
import { useState } from 'react'
import {
  Card,
  DataTable,
  ErrorState,
  Facts,
  Loading,
  Note,
  StatusPill,
  Time,
  applyListView,
  toggleSort,
  type DataColumn,
  type DataTableProps,
  type ListField,
  type ListSort,
} from '../../ui'
import { durationWords } from '../queue/format'
import { RefreshNote } from '../queue/RefreshNote'
import { useSystemHealth } from './queries'
import './health.css'

/**
 * A table of a short, fixed list (a handful of runners, jobs or connections, all in the page's answer): a click on a header sorts it.
 * The choice stays in the page, not the address, because these tables refresh with the page and have nothing to filter by.
 * The order stays as the server sends it until a header is clicked.
 */
function SortableTable<Row>({ fields, ...table }: Omit<DataTableProps<Row>, 'sorting'> & { fields: ListField<Row>[] }) {
  const [sort, setSort] = useState<ListSort>({ key: '', direction: 'asc' })
  const rows = applyListView(table.rows, fields, { q: '', filters: {}, sort })
  return <DataTable {...table} rows={rows} sorting={{ sort, onSort: (key) => setSort(toggleSort(fields, sort, key)) }} />
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="health-section" aria-label={title}>
      <Card flush>
        <h2>{title}</h2>
        {children}
      </Card>
    </section>
  )
}

const runnerFields: ListField<RunnerInfo>[] = [
  { key: 'id', label: 'Runner', sort: (runner) => runner.id },
  { key: 'version', label: 'Version', sort: (runner) => runner.version },
  { key: 'busy', label: 'Busy', kind: 'number', sort: (runner) => runner.busy },
  { key: 'started', label: 'Started', kind: 'time', sort: (runner) => runner.started_at },
  { key: 'seen', label: 'Last seen', kind: 'time', sort: (runner) => runner.last_seen_at },
]

const runnerColumns: DataColumn<RunnerInfo>[] = [
  { key: 'id', header: 'Runner', sortKey: 'id', render: (runner) => <span className="mono">{runner.id}</span> },
  { key: 'version', header: 'Version', sortKey: 'version', render: (runner) => runner.version },
  { key: 'busy', header: 'Busy', sortKey: 'busy', render: (runner) => `${runner.busy} of ${runner.concurrency}` },
  { key: 'started', header: 'Started', sortKey: 'started', render: (runner) => <Time iso={runner.started_at} /> },
  { key: 'seen', header: 'Last seen', sortKey: 'seen', render: (runner) => <Time iso={runner.last_seen_at} /> },
]

interface SyncRow {
  key: string
  name: string
  checkedAt: string | null
  error: string
}

function syncRows(health: SystemHealth): SyncRow[] {
  const inventory = health.sync.inventory
  return [
    { key: 'inventory', name: 'Inventory', checkedAt: inventory.checked_at, error: inventory.error },
    ...health.sync.jobs.map((job: SyncJobStatus) => ({ key: `job-${job.id}`, name: job.title, checkedAt: job.checked_at, error: job.error })),
  ]
}

const syncFields: ListField<SyncRow>[] = [
  { key: 'name', label: 'What', sort: (row) => row.name },
  { key: 'checked', label: 'Checked', kind: 'time', sort: (row) => row.checkedAt },
  // Failing rows first, as "Problems first" reads for a state.
  { key: 'state', label: 'State', kind: 'status', sort: (row) => (row.error === '' ? 1 : 0) },
]

const syncColumns: DataColumn<SyncRow>[] = [
  { key: 'name', header: 'What', sortKey: 'name', render: (row) => row.name },
  { key: 'checked', header: 'Checked', sortKey: 'checked', render: (row) => <Time iso={row.checkedAt} fallback="never" /> },
  { key: 'state', header: 'State', sortKey: 'state', render: (row) => (row.error === '' ? 'OK' : <span className="health-failed">{row.error}</span>) },
]

const kindLabels: Record<ConnectionHealth['kind'], string> = { aws: 'AWS account', github: 'GitHub', slack: 'Slack' }

const connectionFields: ListField<ConnectionHealth>[] = [
  { key: 'kind', label: 'Kind', sort: (connection) => kindLabels[connection.kind] },
  { key: 'name', label: 'Name', sort: (connection) => connection.name },
  { key: 'ok', label: 'Last worked', kind: 'time', sort: (connection) => connection.last_ok_at },
  { key: 'error', label: 'Last error', kind: 'time', sort: (connection) => connection.last_error_at },
]

const connectionColumns: DataColumn<ConnectionHealth>[] = [
  { key: 'kind', header: 'Kind', sortKey: 'kind', render: (connection) => kindLabels[connection.kind] },
  {
    key: 'name',
    header: 'Name',
    sortKey: 'name',
    render: (connection) => (
      <>
        {connection.name} {connection.failing && <StatusPill status="failed" />}
      </>
    ),
  },
  { key: 'ok', header: 'Last worked', sortKey: 'ok', render: (connection) => <Time iso={connection.last_ok_at} /> },
  {
    key: 'error',
    header: 'Last error',
    sortKey: 'error',
    render: (connection) =>
      connection.last_error_at === null ? (
        <span className="queue-muted">None</span>
      ) : (
        <>
          <span className="mono">{connection.last_error_code}</span> <Time iso={connection.last_error_at} />
        </>
      ),
  },
]

interface CounterRow {
  name: string
  hour: number
  day: number
}

const counterColumns: DataColumn<CounterRow>[] = [
  { key: 'name', header: 'What', render: (row) => row.name },
  { key: 'hour', header: 'Last hour', render: (row) => row.hour },
  { key: 'day', header: 'Last day', render: (row) => row.day },
]

function Body({ health }: { health: SystemHealth }) {
  const counters: CounterRow[] = [
    { name: 'Expired leases', ...health.counters.lease_expired },
    { name: 'Log batches not stored', ...health.counters.log_persist_failed },
    { name: 'Sync failures', ...health.counters.sync_failed },
  ]
  const noRunner = `No runner has reported for ${durationWords(health.runner_gone_after_seconds)}.`
  return (
    <>
      {health.problems.length === 0 ? (
        <Note tone="success" className="health-problems">
          Everything is working
        </Note>
      ) : (
        <div className="health-problems">
          {health.problems.map((problem) => (
            <Note key={problem} tone="error">
              {problem}
            </Note>
          ))}
        </div>
      )}
      <div className="health-sections">
        <Section title="Runners">
          <SortableTable fields={runnerFields} label="Runners" columns={runnerColumns} rows={health.runners} rowKey={(runner) => runner.id} empty={<p className="health-note">{noRunner}</p>} />
        </Section>
        <Section title="Queue">
          <Facts
            className="health-facts"
            items={[
              { label: 'Queued legs', value: health.queue.queued_legs },
              { label: 'Oldest queued', value: <Time iso={health.queue.oldest_queued_at} fallback="No legs queued" /> },
              { label: 'Active runs', value: health.queue.active_runs },
            ]}
          />
        </Section>
        <Section title="Sync">
          <SortableTable fields={syncFields} label="Sync" columns={syncColumns} rows={syncRows(health)} rowKey={(row) => row.key} empty={null} />
        </Section>
        <Section title="Connections">
          <SortableTable
            fields={connectionFields}
            label="Connections"
            columns={connectionColumns}
            rows={health.connections}
            rowKey={(connection) => `${connection.kind}-${connection.name}`}
            empty={<p className="health-note">No connections are set up</p>}
          />
        </Section>
        <Section title="Notifications">
          <Facts
            className="health-facts"
            items={[
              { label: 'Pending', value: health.notifications.pending },
              { label: 'Failed in the last day', value: health.notifications.failed_last_day },
              { label: 'Oldest pending', value: <Time iso={health.notifications.oldest_pending_at} fallback="None pending" /> },
            ]}
          />
        </Section>
        <Section title="Recent failures">
          <DataTable label="Recent failures" columns={counterColumns} rows={counters} rowKey={(row) => row.name} empty={null} />
        </Section>
      </div>
    </>
  )
}

export function HealthPage() {
  const query = useSystemHealth()
  if (query.isPending) return <Loading />
  if (query.data === undefined) return <ErrorState error={query.error!} onRetry={() => void query.refetch()} />
  return (
    <>
      <RefreshNote failed={query.isError} fetchedAt={query.dataUpdatedAt} />
      <Body health={query.data} />
    </>
  )
}
