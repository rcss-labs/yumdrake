import { useMemo, useState } from 'react'
import type { MouseEvent } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { errorMessage } from '../../api/client'
import type { Schedule } from '../../api/types'
import { canSomewhere } from '../../auth/permissions'
import { useMe } from '../../auth/session'
import { Card, EmptyState, ErrorState, FilterBar, Loading, Note, PageHeader, SortHeader, useListView, usualOrder, usualSort, type ListField } from '../../ui'
import { Avatar, DayDots, EnvChip, OutcomePill, StatePill, repeatsLine } from './scheduleText'
import { absoluteTime, onceDateText, relativeIn } from './scheduleTime'
import { usePauseSchedule, useResumeSchedule, useSchedules } from './queries'
import { useWeekStart } from '../settings/queries'
import { useNow } from './useNow'
import './schedules.css'

const stateLabels: Record<string, string> = { active: 'Active', paused: 'Paused', done: 'Done' }
const stateOrder: Record<string, number> = { paused: 0, active: 1, done: 2 }

// The keys are the address parameters the page has always used (job, environment, owner, state), so old links keep working.
function scheduleFields(withLabels: boolean, jobTitles: Map<string, string>, ownerNames: Map<string, string>): ListField<Schedule>[] {
  return [
    { key: 'name', label: 'Schedule', sort: (schedule) => schedule.name },
    { key: 'job', label: 'Job', values: (schedule) => schedule.job_id, valueLabel: (id) => jobTitles.get(id) ?? id, sort: (schedule) => schedule.job_title || schedule.job_id },
    { key: 'environment', label: 'Environment', values: (schedule) => schedule.environment, sort: (schedule) => schedule.environment },
    ...(withLabels ? [{ key: 'label', label: 'Label', values: (schedule: Schedule) => schedule.label, empty: 'No label', sort: (schedule: Schedule) => schedule.label }] : []),
    { key: 'repeats', label: 'Repeats', sort: (schedule) => schedule.when },
    { key: 'next', label: 'Next start', kind: 'due', sort: (schedule) => (schedule.state === 'active' && schedule.next_fire_at ? Date.parse(schedule.next_fire_at) : null) },
    { key: 'last', label: 'Last run', kind: 'time', time: (schedule) => schedule.last_firing?.fired_at, sort: (schedule) => schedule.last_firing?.fired_at },
    { key: 'owner', label: 'Owner', values: (schedule) => String(schedule.owner_id), valueLabel: (id) => ownerNames.get(id) ?? id, sort: (schedule) => schedule.owner_name },
    { key: 'state', label: 'State', kind: 'status', values: (schedule) => schedule.state, valueLabel: (state) => stateLabels[state] ?? state, sort: (schedule) => stateOrder[schedule.state] ?? 3 },
  ]
}

/** The soonest next run among the active schedules. */
function nextToStart(all: Schedule[]): Schedule | undefined {
  return all
    .filter((schedule) => schedule.state === 'active' && schedule.next_fire_at !== null)
    .sort((a, b) => Date.parse(a.next_fire_at!) - Date.parse(b.next_fire_at!))[0]
}

function NextRun({ schedule, now }: { schedule: Schedule; now: number }) {
  if (schedule.state === 'paused') {
    return (
      <>
        <div className="schedules-next schedules-warn">Paused</div>
        <div className="schedules-sub">Resume to schedule again</div>
      </>
    )
  }
  if (schedule.state === 'done' || schedule.next_fire_at === null) {
    return (
      <>
        <div className="schedules-next schedules-quiet">No more runs</div>
        <div className="schedules-sub">Finished</div>
      </>
    )
  }
  return (
    <>
      <div className="schedules-next">{relativeIn(schedule.next_fire_at, now, schedule.timezone)}</div>
      <div className="schedules-sub">{absoluteTime(schedule.next_fire_at, schedule.timezone)}</div>
    </>
  )
}

export function SchedulesPage() {
  const weekStart = useWeekStart()
  const me = useMe()
  const navigate = useNavigate()
  const now = useNow()
  const everything = useSchedules()
  const pause = usePauseSchedule()
  const resume = useResumeSchedule()
  const [failure, setFailure] = useState('')

  const toggle = async (schedule: Schedule) => {
    setFailure('')
    try {
      await (schedule.state === 'active' ? pause : resume).mutateAsync(schedule)
    } catch (error) {
      setFailure(errorMessage(error))
    }
  }

  const all = useMemo(() => everything.data?.schedules ?? [], [everything.data])
  const count = (state: string) => all.filter((schedule) => schedule.state === state).length
  const pausedBySystem = all.filter((schedule) => schedule.state === 'paused' && schedule.pause_reason !== '').length
  const next = nextToStart(all)
  const hasLabels = all.some((schedule) => schedule.label !== '')
  const jobTitles = useMemo(() => new Map(all.map((schedule) => [schedule.job_id, schedule.job_title || schedule.job_id])), [all])
  const ownerNames = useMemo(() => new Map(all.map((schedule) => [String(schedule.owner_id), schedule.owner_name])), [all])
  const fields = useMemo(() => [usualOrder(all), ...scheduleFields(hasLabels, jobTitles, ownerNames)], [all, hasLabels, jobTitles, ownerNames])
  const list = useListView({ fields, defaultSort: usualSort, text: (schedule) => `${schedule.name} ${schedule.job_title || schedule.job_id} ${schedule.environment}` })
  const rows = list.apply(all)

  // A click anywhere on a row opens the schedule, except on the name link, the run link and the switch, which do their own thing.
  const openFromRow = (event: MouseEvent, schedule: Schedule) => {
    if ((event.target as HTMLElement).closest('a, button')) return
    navigate(`/schedules/${schedule.id}`)
  }

  return (
    <>
      <PageHeader
        title="Schedules"
        lead="Runs that start on their own, once or every week. Each one runs as the person who saved it, with the same checks as a run started by hand."
        actions={
          canSomewhere(me, 'manage_schedules') ? (
            <Link className="ui-btn ui-btn-primary" to="/schedules/new">
              New schedule
            </Link>
          ) : undefined
        }
      />
      <div className="schedules-tiles">
        <div className="schedules-tile" role="group" aria-label="Active">
          <div className="schedules-tile-label">Active</div>
          <div className="schedules-tile-number">{count('active')}</div>
        </div>
        <div className="schedules-tile" role="group" aria-label="Paused">
          <div className="schedules-tile-label">Paused</div>
          <div className="schedules-tile-count">
            <span className="schedules-tile-number">{count('paused')}</span>
            {pausedBySystem > 0 && <span className="schedules-warn schedules-small">{pausedBySystem} paused by the system</span>}
          </div>
        </div>
        <div className="schedules-tile" role="group" aria-label="Next to start">
          <div className="schedules-tile-label">Next to start</div>
          <div className="schedules-tile-name">{next ? next.name : 'Nothing scheduled'}</div>
          {next?.next_fire_at && (
            <div className="schedules-tile-when">
              {absoluteTime(next.next_fire_at, next.timezone)} · {relativeIn(next.next_fire_at, now, next.timezone)}
            </div>
          )}
        </div>
      </div>
      {(all.length > 0 || list.filtered) && (
        <FilterBar list={list} rows={all} shown={rows.length} noun={['schedule', 'schedules']} searchLabel="Search by name, job or environment" />
      )}
      {failure && <Note tone="error">{failure}</Note>}
      {everything.isPending && <Loading />}
      {everything.isError && <ErrorState error={everything.error} onRetry={() => void everything.refetch()} />}
      {everything.data && (
        <Card flush>
          {rows.length === 0 ? (
            all.length === 0 ? (
              <EmptyState title="No schedules yet">Nothing is scheduled yet.</EmptyState>
            ) : (
              <EmptyState title="No schedules match">Change or remove a filter, or clear the search.</EmptyState>
            )
          ) : (
            <div className="ui-table-scroll">
              <table className="ui-table schedules-table" aria-label="Schedules">
                <thead>
                  <tr>
                    <SortHeader header="Schedule" sortKey="name" sorting={list.sorting} />
                    <SortHeader header="Repeats" sortKey="repeats" sorting={list.sorting} />
                    <SortHeader header="Next run" sortKey="next" sorting={list.sorting} />
                    <SortHeader header="Last run" sortKey="last" sorting={list.sorting} />
                    <SortHeader header="Owner" sortKey="owner" sorting={list.sorting} />
                    <SortHeader header="On" sortKey="state" sorting={list.sorting} className="schedules-end" />
                  </tr>
                </thead>
                <tbody>
                  {rows.map((schedule) => (
                    <tr key={schedule.id} className="schedules-row" onClick={(event) => openFromRow(event, schedule)}>
                      <td>
                        <div className="schedules-name">
                          <Link to={`/schedules/${schedule.id}`}>{schedule.name}</Link>
                          <StatePill state={schedule.state} />
                        </div>
                        <div className="schedules-sub">
                          {schedule.job_title || schedule.job_id} <span aria-hidden="true">·</span> <EnvChip name={schedule.environment} />
                        </div>
                      </td>
                      <td>
                        {schedule.kind === 'weekly' ? (
                          <DayDots days={schedule.weekdays} />
                        ) : (
                          <div className="schedules-once">Once · {schedule.once_at ? onceDateText(schedule.once_at, schedule.timezone) : ''}</div>
                        )}
                        <div className="schedules-sub">{repeatsLine(schedule, weekStart)}</div>
                      </td>
                      <td>
                        <NextRun schedule={schedule} now={now} />
                      </td>
                      <td>
                        {schedule.last_firing ? (
                          <>
                            <OutcomePill firing={schedule.last_firing} />
                            <div className="schedules-sub">{absoluteTime(schedule.last_firing.fired_at, schedule.timezone)}</div>
                          </>
                        ) : (
                          <span className="schedules-quiet">Not yet</span>
                        )}
                      </td>
                      <td>
                        <div className="schedules-owner">
                          <Avatar name={schedule.owner_name} />
                          <span>{schedule.owner_name}</span>
                        </div>
                      </td>
                      <td className="schedules-end">
                        {schedule.state === 'done' ? (
                          <span className="schedules-sub">Finished</span>
                        ) : schedule.can_manage ? (
                          <button
                            type="button"
                            role="switch"
                            aria-checked={schedule.state === 'active'}
                            aria-label={`${schedule.state === 'active' ? 'Pause' : 'Resume'} ${schedule.name}`}
                            className="schedules-switch"
                            onClick={() => void toggle(schedule)}
                          />
                        ) : null}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>
      )}
    </>
  )
}
