import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { errorMessage } from '../../api/client'
import { ApiError } from '../../api/error'
import type { ScheduleDetail, WeekStart } from '../../api/types'
import { Button, Card, ConfirmDialog, ErrorState, Loading, Note, PageHeader } from '../../ui'
import { Avatar, DayDots, EnvChip, OutcomePill, StatePill, whenText } from './scheduleText'
import { absoluteTime, onceDateText, relativeIn, upcomingRuns } from './scheduleTime'
import { useDeleteSchedule, usePauseSchedule, useResumeSchedule, useSchedule } from './queries'
import { useWeekStart } from '../settings/queries'
import { useNow } from './useNow'
import './schedules.css'

const PAUSED_BY_PERSON = 'Paused by you. It starts no runs until you resume it.'

/** "Backend and microservices in hetzner-01, Mon–Fri at 20:00 (Europe/Berlin)". */
function sentence(schedule: ScheduleDetail, weekStart: WeekStart): string {
  const when =
    schedule.kind === 'weekly' || schedule.once_at === null
      ? whenText(schedule, weekStart)
      : `once on ${onceDateText(schedule.once_at, schedule.timezone)} at ${absoluteTime(schedule.once_at, schedule.timezone).split(' · ')[1]}`
  return `${schedule.job_title || schedule.job_id} in ${schedule.environment}, ${when} (${schedule.timezone})`
}

function WhatItRuns({ schedule }: { schedule: ScheduleDetail }) {
  return (
    <Card role="region" aria-label="What it runs">
      <h2>What it runs</h2>
      <dl className="schedules-facts">
        <dt>Job</dt>
        <dd>
          <Link to={`/jobs/${encodeURIComponent(schedule.job_id)}`}>{schedule.job_title || schedule.job_id}</Link>
        </dd>
        <dt>Environment</dt>
        <dd>
          <EnvChip name={schedule.environment} />
        </dd>
      </dl>
      <ul className="schedules-groups">
        {Object.entries(schedule.selection).map(([group, chosen]) => (
          <li key={group} className="schedules-group">
            <div className="schedules-group-head">
              <span>{group}</span>
              {chosen.version && <span className="schedules-version mono">{chosen.version}</span>}
            </div>
            <ul className="schedules-chips">
              {Object.entries(chosen.services ?? {}).map(([service, own]) => (
                <li key={service}>{own ? `${service}@${own}` : service}</li>
              ))}
            </ul>
          </li>
        ))}
      </ul>
    </Card>
  )
}

function When({ schedule, now }: { schedule: ScheduleDetail; now: number }) {
  const weekStart = useWeekStart()
  const coming =
    schedule.state === 'active'
      ? upcomingRuns({ kind: schedule.kind, weekdays: schedule.weekdays, time: schedule.time, onceAt: schedule.once_at, timezone: schedule.timezone }, now, 3)
      : []
  return (
    <Card role="region" aria-label="When" className="schedules-when-card">
      <h2>When</h2>
      <div className="schedules-when-big">{whenText(schedule, weekStart)}</div>
      <div className="schedules-zone">{schedule.timezone}</div>
      {schedule.kind === 'weekly' && (
        <div className="schedules-when">
          <DayDots days={schedule.weekdays} large />
        </div>
      )}
      <h3 className="schedules-label">Coming up</h3>
      {coming.length > 0 ? (
        <ol className="schedules-times" aria-label="Coming up">
          {coming.map((iso) => (
            <li key={iso}>
              <span>{absoluteTime(iso, schedule.timezone)}</span>
              <span>{relativeIn(iso, now, schedule.timezone)}</span>
            </li>
          ))}
        </ol>
      ) : (
        <div className="schedules-none">{schedule.state === 'paused' ? 'Nothing while paused.' : 'It has finished.'}</div>
      )}
      <div className="schedules-runas">
        <Avatar name={schedule.owner_name} />
        Runs as {schedule.owner_name}
      </div>
    </Card>
  )
}

function History({ schedule }: { schedule: ScheduleDetail }) {
  return (
    <Card flush className="schedules-history">
      <div className="schedules-history-head">
        <h2>History</h2>
        <span>Last 50 times it came due</span>
      </div>
      {schedule.firings.length === 0 ? (
        <div className="schedules-history-empty">Hasn't come due yet. Each time it does, you'll see what happened here.</div>
      ) : (
        <ol className="schedules-history-list" aria-label="History">
          {schedule.firings.map((firing) => (
            <li key={`${firing.fired_at}-${firing.outcome}`}>
              <span>{absoluteTime(firing.fired_at, schedule.timezone)}</span>
              <span>
                <OutcomePill firing={{ ...firing, run_id: null }} />
              </span>
              <span>{firing.reason || (firing.outcome === 'created' ? 'Planned and started' : '')}</span>
              {firing.run_id !== null ? <Link to={`/runs/${firing.run_id}`}>Run #{firing.run_id}</Link> : <span />}
            </li>
          ))}
        </ol>
      )}
    </Card>
  )
}

export function SchedulePage() {
  const weekStart = useWeekStart()
  const { id = '' } = useParams()
  const navigate = useNavigate()
  const now = useNow()
  const query = useSchedule(id)
  const pause = usePauseSchedule()
  const resume = useResumeSchedule()
  const remove = useDeleteSchedule()
  const [confirming, setConfirming] = useState(false)
  const [leaving, setLeaving] = useState(false)
  const [failure, setFailure] = useState('')

  const act = async (run: () => Promise<unknown>) => {
    setFailure('')
    try {
      await run()
    } catch (error) {
      setFailure(errorMessage(error))
    }
  }

  // Once deleted, the schedule's own address answers 404 until the router has left it.
  if (query.isPending || leaving) return <Loading />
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

  const deleteIt = async () => {
    setConfirming(false)
    setFailure('')
    setLeaving(true)
    try {
      await remove.mutateAsync(schedule)
      navigate('/schedules')
    } catch (error) {
      setLeaving(false)
      setFailure(errorMessage(error))
    }
  }

  return (
    <>
      <PageHeader
        crumbs={
          <>
            <Link to="/schedules">Schedules</Link>
            <span aria-hidden="true">/</span>
            <span>{schedule.name}</span>
          </>
        }
        title={
          <>
            {schedule.name} <StatePill state={schedule.state} />
          </>
        }
        lead={sentence(schedule, weekStart)}
        actions={
          schedule.can_manage ? (
            <>
              {schedule.state !== 'done' && (
                <Button onClick={() => void act(() => (schedule.state === 'active' ? pause : resume).mutateAsync(schedule))}>
                  {schedule.state === 'active' ? 'Pause' : 'Resume'}
                </Button>
              )}
              <Link className="ui-btn" to={`/schedules/${schedule.id}/edit`}>
                Edit
              </Link>
              <Button variant="danger" className="schedules-ghost" onClick={() => setConfirming(true)}>
                Delete
              </Button>
            </>
          ) : undefined
        }
      />
      <div className="schedules-page">
        {failure && <Note tone="error">{failure}</Note>}
        {schedule.state === 'paused' && (
          <div className="schedules-banner" role="status">
            <div>
              <strong>Paused</strong>
              {schedule.pause_reason || PAUSED_BY_PERSON}
            </div>
          </div>
        )}
        <div className="schedules-cards">
          <WhatItRuns schedule={schedule} />
          <When schedule={schedule} now={now} />
        </div>
        <History schedule={schedule} />
      </div>
      <ConfirmDialog
        open={confirming}
        title={`Delete ${schedule.name}?`}
        body="It won't start any more runs. Runs it already started stay in Runs."
        confirmLabel="Delete schedule"
        danger
        onConfirm={() => void deleteIt()}
        onCancel={() => setConfirming(false)}
      />
    </>
  )
}
