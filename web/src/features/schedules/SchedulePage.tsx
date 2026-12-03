import { Link, useParams } from 'react-router-dom'
import { ApiError } from '../../api/error'
import type { FiringOutcome, ScheduleFiring } from '../../api/types'
import { Card, DataTable, EmptyState, ErrorState, Facts, Loading, Note, PageHeader, Time, type DataColumn } from '../../ui'
import { NextText } from './scheduleText'
import { useSchedule } from './queries'
import './schedules.css'

const firingColumns: DataColumn<ScheduleFiring>[] = [
  { key: 'at', header: 'Due', render: (firing) => <Time iso={firing.fired_at} /> },
  { key: 'outcome', header: 'Outcome', render: (firing) => firing.outcome as FiringOutcome },
  { key: 'reason', header: 'Reason', render: (firing) => firing.reason || '-' },
  { key: 'run', header: 'Run', render: (firing) => (firing.run_id === null ? '-' : <Link to={`/runs/${firing.run_id}`}>#{firing.run_id}</Link>) },
]

export function SchedulePage() {
  const { id = '' } = useParams()
  const query = useSchedule(id)
  if (query.isPending) return <Loading />
  if (query.isError) {
    if (query.error instanceof ApiError && query.error.status === 404) {
      return (
        <>
          <PageHeader title="Schedule not found" lead="There is no schedule at this address. It may have been deleted." />
          <Card>
            <Link to="/schedules">Go to Schedules</Link>
          </Card>
        </>
      )
    }
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  }
  const schedule = query.data
  const groups = Object.entries(schedule.selection)

  return (
    <>
      <PageHeader
        title={schedule.name}
        lead={`${schedule.job_title || schedule.job_id} in ${schedule.environment}`}
        actions={
          schedule.can_manage ? (
            <Link className="ui-btn" to={`/schedules/${schedule.id}/edit`}>
              Edit
            </Link>
          ) : undefined
        }
      />
      {schedule.state === 'paused' && <Note>Paused{schedule.pause_reason ? `: ${schedule.pause_reason}` : ''}.</Note>}
      <Card>
        <Facts
          items={[
            { label: 'Job', value: <Link to={`/jobs/${encodeURIComponent(schedule.job_id)}`}>{schedule.job_title || schedule.job_id}</Link> },
            { label: 'Environment', value: <span className="mono">{schedule.environment}</span> },
            { label: 'When', value: schedule.when },
            { label: 'Next', value: <NextText schedule={schedule} /> },
            { label: 'State', value: schedule.state },
            { label: 'Owner', value: schedule.owner_name },
          ]}
        />
      </Card>
      <Card>
        <h2>What it runs</h2>
        <ul className="schedules-selection">
          {groups.map(([group, chosen]) => (
            <li key={group}>
              {group}
              {chosen.version ? ` at ${chosen.version}` : ''}: {Object.entries(chosen.services ?? {}).map(([service, own]) => (own ? `${service}@${own}` : service)).join(', ')}
            </li>
          ))}
        </ul>
      </Card>
      <Card flush>
        <h2 className="schedules-title">Firings</h2>
        <DataTable
          label="Firings"
          columns={firingColumns}
          rows={schedule.firings}
          rowKey={(firing) => `${firing.fired_at}-${firing.outcome}`}
          empty={<EmptyState title="Not fired yet">Each time the schedule comes due, the result is listed here.</EmptyState>}
        />
      </Card>
    </>
  )
}
