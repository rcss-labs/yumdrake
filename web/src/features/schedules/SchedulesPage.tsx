import { useState } from 'react'
import type { MouseEvent } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { errorMessage } from '../../api/client'
import type { Schedule } from '../../api/types'
import { canSomewhere } from '../../auth/permissions'
import { useMe } from '../../auth/session'
import { Card, EmptyState, ErrorState, Field, Loading, Note, PageHeader, SearchBox, Segmented, Select } from '../../ui'
import { Avatar, DayDots, EnvChip, OutcomePill, StatePill, repeatsLine } from './scheduleText'
import { absoluteTime, onceDateText, relativeIn } from './scheduleTime'
import { usePauseSchedule, useResumeSchedule, useSchedules } from './queries'
import { useWeekStart } from '../settings/queries'
import { useNow } from './useNow'
import './schedules.css'

const filterNames = ['job', 'environment', 'owner', 'state'] as const
const states = [
  { value: '', label: 'All' },
  { value: 'active', label: 'Active' },
  { value: 'paused', label: 'Paused' },
  { value: 'done', label: 'Done' },
]

const matches = (schedule: Schedule, search: string) =>
  `${schedule.name} ${schedule.job_title || schedule.job_id} ${schedule.environment}`.toLowerCase().includes(search.trim().toLowerCase())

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
  const [params, setParams] = useSearchParams()
  const filter = Object.fromEntries(filterNames.map((name) => [name, params.get(name) ?? '']))
  const everything = useSchedules()
  const shown = useSchedules(filter)
  const pause = usePauseSchedule()
  const resume = useResumeSchedule()
  const [search, setSearch] = useState('')
  const [failure, setFailure] = useState('')

  const toggle = async (schedule: Schedule) => {
    setFailure('')
    try {
      await (schedule.state === 'active' ? pause : resume).mutateAsync(schedule)
    } catch (error) {
      setFailure(errorMessage(error))
    }
  }

  const all = everything.data?.schedules ?? []
  const count = (state: string) => (state === '' ? all.length : all.filter((schedule) => schedule.state === state).length)
  const pausedBySystem = all.filter((schedule) => schedule.state === 'paused' && schedule.pause_reason !== '').length
  const next = nextToStart(all)
  const jobs = [...new Map(all.map((schedule) => [schedule.job_id, schedule.job_title || schedule.job_id])).entries()]
  const environments = [...new Set(all.map((schedule) => schedule.environment))].sort()
  const owners = [...new Map(all.map((schedule) => [schedule.owner_id, schedule.owner_name])).entries()]
  const rows = (shown.data?.schedules ?? []).filter((schedule) => matches(schedule, search))
  const choose = (name: string, value: string) => {
    const nextParams = new URLSearchParams(params)
    if (value === '') nextParams.delete(name)
    else nextParams.set(name, value)
    setParams(nextParams)
  }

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
      <div className="schedules-toolbar">
        <SearchBox label="Search by name, job or environment" value={search} onChange={setSearch} className="schedules-search" />
        <Segmented
          label="State"
          value={filter.state ?? ''}
          onChange={(value) => choose('state', value)}
          options={states.map((state) => ({ ...state, count: count(state.value) }))}
        />
        <Field label="Job" className="schedules-inline-field">
          <Select size="sm" value={filter.job} onChange={(event) => choose('job', event.target.value)}>
            <option value="">All jobs</option>
            {jobs.map(([id, title]) => (
              <option key={id} value={id}>
                {title}
              </option>
            ))}
          </Select>
        </Field>
        <Field label="Environment" className="schedules-inline-field">
          <Select size="sm" value={filter.environment} onChange={(event) => choose('environment', event.target.value)}>
            <option value="">All environments</option>
            {environments.map((name) => (
              <option key={name} value={name}>
                {name}
              </option>
            ))}
          </Select>
        </Field>
        <Field label="Owner" className="schedules-inline-field">
          <Select size="sm" value={filter.owner} onChange={(event) => choose('owner', event.target.value)}>
            <option value="">Everyone</option>
            {owners.map(([id, name]) => (
              <option key={id} value={String(id)}>
                {name}
              </option>
            ))}
          </Select>
        </Field>
      </div>
      {failure && <Note tone="error">{failure}</Note>}
      {shown.isPending && <Loading />}
      {shown.isError && <ErrorState error={shown.error} onRetry={() => void shown.refetch()} />}
      {shown.data && (
        <Card flush>
          {rows.length === 0 ? (
            all.length === 0 ? (
              <EmptyState title="No schedules yet">Nothing is scheduled yet.</EmptyState>
            ) : (
              <EmptyState title="No schedules match">Try another state or clear the search.</EmptyState>
            )
          ) : (
            <div className="ui-table-scroll">
              <table className="ui-table schedules-table" aria-label="Schedules">
                <thead>
                  <tr>
                    <th scope="col">Schedule</th>
                    <th scope="col">Repeats</th>
                    <th scope="col">Next run</th>
                    <th scope="col">Last run</th>
                    <th scope="col">Owner</th>
                    <th scope="col" className="schedules-end">
                      On
                    </th>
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
