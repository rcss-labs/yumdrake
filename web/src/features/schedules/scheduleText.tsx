import type { ReactNode } from 'react'
import { Link } from 'react-router-dom'
import type { FiringOutcome, Schedule, ScheduleFiring, ScheduleState } from '../../api/types'
import { absoluteTime, dayInitials, daysInWords, daysText, initials, onceDateText, tzCity } from './scheduleTime'

type Tone = 'ok' | 'wait' | 'bad' | 'mute'

const stateTone: Record<ScheduleState, Tone> = { active: 'ok', paused: 'wait', done: 'mute' }
const stateLabel: Record<ScheduleState, string> = { active: 'Active', paused: 'Paused', done: 'Done' }
const outcomeTone: Record<FiringOutcome, Tone> = { created: 'ok', refused: 'bad', missed: 'wait', skipped: 'mute' }
const outcomeLabel: Record<FiringOutcome, string> = { created: 'Started', refused: 'Refused', missed: 'Missed', skipped: 'Skipped' }

/** A small coloured label; the words always say what the colour means. */
export function Pill({ tone, children, title }: { tone: Tone; children: ReactNode; title?: string }) {
  return (
    <span className="schedules-pill" data-tone={tone} title={title}>
      {children}
    </span>
  )
}

export function StatePill({ state }: { state: ScheduleState }) {
  return <Pill tone={stateTone[state]}>{stateLabel[state]}</Pill>
}

/** How one due time went: "Started #104" (a link to the run), "Refused", "Missed" or "Skipped". The reason is the tooltip. */
export function OutcomePill({ firing }: { firing: ScheduleFiring }) {
  if (firing.outcome === 'created' && firing.run_id !== null) {
    return (
      <Pill tone="ok">
        <Link to={`/runs/${firing.run_id}`}>Started #{firing.run_id}</Link>
      </Pill>
    )
  }
  return (
    <Pill tone={outcomeTone[firing.outcome]} title={firing.reason || undefined}>
      {outcomeLabel[firing.outcome]}
    </Pill>
  )
}

/** Seven squares, Sunday first, filled for the chosen days. The words for a screen reader are on the group. */
export function DayDots({ days, large = false }: { days: number[]; large?: boolean }) {
  return (
    <span className="schedules-dots" data-large={large || undefined} role="img" aria-label={daysInWords(days)}>
      {dayInitials.map((letter, day) => (
        <span key={day} className="schedules-dot" data-on={days.includes(day) || undefined} aria-hidden="true">
          {letter}
        </span>
      ))}
    </span>
  )
}

export function Avatar({ name }: { name: string }) {
  return (
    <span className="schedules-avatar" aria-hidden="true">
      {initials(name)}
    </span>
  )
}

export function EnvChip({ name }: { name: string }) {
  return <span className="schedules-env mono">{name}</span>
}

/** "Mon–Fri at 20:00" or "Once, Thu 3 Dec at 22:00". */
export function whenText(schedule: Pick<Schedule, 'kind' | 'weekdays' | 'time' | 'once_at' | 'timezone'>): string {
  if (schedule.kind === 'weekly') return `${daysText(schedule.weekdays)} at ${schedule.time}`
  if (schedule.once_at === null) return 'Once'
  const time = absoluteTime(schedule.once_at, schedule.timezone).split(' · ')[1]
  return `Once, ${onceDateText(schedule.once_at, schedule.timezone)} at ${time}`
}

/** The second line of the Repeats column: "Mon–Fri at 20:00 · Berlin". */
export function repeatsLine(schedule: Schedule): string {
  const city = tzCity(schedule.timezone)
  if (schedule.kind === 'weekly') return `${whenText(schedule)} · ${city}`
  const time = schedule.once_at === null ? '' : absoluteTime(schedule.once_at, schedule.timezone).split(' · ')[1]
  return `At ${time} · ${city}`
}
