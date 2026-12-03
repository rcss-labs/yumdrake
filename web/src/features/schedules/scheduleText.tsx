import { Link } from 'react-router-dom'
import type { Schedule, ScheduleFiring } from '../../api/types'
import { Time } from '../../ui'

/** One firing in a sentence: what it did and why, with a link to the run it made. */
export function FiringText({ firing }: { firing: ScheduleFiring }) {
  if (firing.outcome === 'created' && firing.run_id !== null) {
    return (
      <>
        Started <Link to={`/runs/${firing.run_id}`}>#{firing.run_id}</Link>
      </>
    )
  }
  const word = firing.outcome.charAt(0).toUpperCase() + firing.outcome.slice(1)
  return <>{firing.reason ? `${word}: ${firing.reason}` : word}</>
}

/** The Next column: the next firing time, or why there is none. */
export function NextText({ schedule }: { schedule: Schedule }) {
  if (schedule.state === 'paused') {
    return (
      <>
        <span>paused</span>
        {schedule.pause_reason && <span className="schedules-sub">{schedule.pause_reason}</span>}
      </>
    )
  }
  if (schedule.state === 'done' || schedule.next_fire_at === null) return <span>done</span>
  return <Time iso={schedule.next_fire_at} />
}
