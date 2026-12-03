import type { WeekStart } from '../../api/types'

/** How far a zone is ahead of UTC at an instant, in milliseconds. */
function offsetAt(instant: number, timeZone: string): number {
  const parts = Object.fromEntries(
    new Intl.DateTimeFormat('en-US', { timeZone, hourCycle: 'h23', year: 'numeric', month: 'numeric', day: 'numeric', hour: 'numeric', minute: 'numeric', second: 'numeric' })
      .formatToParts(new Date(instant))
      .map((part) => [part.type, Number(part.value)]),
  )
  const asUtc = Date.UTC(parts.year!, parts.month! - 1, parts.day!, parts.hour!, parts.minute!, parts.second!)
  return asUtc - Math.floor(instant / 1000) * 1000
}

/**
 * The instant of a wall-clock date ("2026-12-03") and time ("22:00") in a time zone, as ISO 8601 in UTC, by the server's rules:
 * a time that occurs twice (the clock goes back) is its first occurrence, and a time that does not exist (a daylight-saving gap)
 * is the first instant after the gap. '' when the date or time is unreadable.
 */
export function zonedInstant(date: string, time: string, timeZone: string): string {
  const day = /^(\d{4})-(\d{2})-(\d{2})$/.exec(date)
  const clock = /^(\d{2}):(\d{2})$/.exec(time)
  if (!day || !clock) return ''
  const local = Date.UTC(Number(day[1]), Number(day[2]) - 1, Number(day[3]), Number(clock[1]), Number(clock[2]))
  const before = offsetAt(local - 86_400_000, timeZone)
  const after = offsetAt(local + 86_400_000, timeZone)
  // A candidate is real when the zone shows the wall-clock time at it; the earliest real one wins.
  const real = [before, after].map((offset) => local - offset).filter((instant) => offsetAt(instant, timeZone) === local - instant)
  if (real.length > 0) return new Date(Math.min(...real)).toISOString()
  // In a gap: the first whole second at which the offset has changed.
  let low = Math.floor(local / 1000) - 86_400
  let high = Math.floor(local / 1000) + 86_400
  while (high - low > 1) {
    const middle = low + Math.floor((high - low) / 2)
    if (offsetAt(middle * 1000, timeZone) === before) low = middle
    else high = middle
  }
  return new Date(high * 1000).toISOString()
}

/** The date ("2026-12-03") and time ("22:00") an instant has in a time zone. */
export function zonedParts(iso: string, timeZone: string): { date: string; time: string } {
  const parts = Object.fromEntries(
    new Intl.DateTimeFormat('en-CA', { timeZone, hourCycle: 'h23', year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
      .formatToParts(new Date(iso))
      .map((part) => [part.type, part.value]),
  )
  return { date: `${parts.year}-${parts.month}-${parts.day}`, time: `${parts.hour}:${parts.minute}` }
}

/** Every zone the browser knows, with the browser's own and UTC always present. */
export function timeZones(browser: string, extra: string[] = []): string[] {
  const known = typeof Intl.supportedValuesOf === 'function' ? Intl.supportedValuesOf('timeZone') : []
  return [...new Set([browser, 'UTC', ...extra, ...known])].sort()
}

export const browserTimeZone = () => Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'

export const dayShort = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat']
export const dayFull = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday']
export const dayInitials = ['S', 'M', 'T', 'W', 'T', 'F', 'S']

/** The seven weekdays (0 = Sunday, as the server numbers them) from the first day of the week. */
export const weekOrder = (weekStart: WeekStart): number[] => (weekStart === 'monday' ? [1, 2, 3, 4, 5, 6, 0] : [0, 1, 2, 3, 4, 5, 6])

const sortedDays = (days: number[], weekStart: WeekStart) => {
  const order = weekOrder(weekStart)
  return [...new Set(days)].sort((a, b) => order.indexOf(a) - order.indexOf(b))
}

/** The weekdays in a few words: "Every day", "Sun–Thu", "Mon–Fri", or the short names from the first day of the week. */
export function daysText(days: number[], weekStart: WeekStart = 'sunday'): string {
  const sorted = sortedDays(days, weekStart)
  const key = [...sorted].sort((a, b) => a - b).join(',')
  if (key === '0,1,2,3,4,5,6') return 'Every day'
  if (key === '0,1,2,3,4') return 'Sun–Thu'
  if (key === '1,2,3,4,5') return 'Mon–Fri'
  return sorted.map((day) => dayShort[day]).join(', ')
}

/** The weekdays spelled out, for a screen reader. */
export function daysInWords(days: number[], weekStart: WeekStart = 'sunday'): string {
  const sorted = sortedDays(days, weekStart)
  return sorted.length === 7 ? 'Every day' : sorted.map((day) => dayFull[day]).join(', ')
}

/** "Los Angeles" from "America/Los_Angeles"; a zone without a city is shown as it is. */
export const tzCity = (timeZone: string) => (timeZone.split('/').pop() ?? timeZone).replace(/_/g, ' ')

function partsIn(iso: string, timeZone: string) {
  return Object.fromEntries(
    new Intl.DateTimeFormat('en-US', { timeZone, hourCycle: 'h23', weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' })
      .formatToParts(new Date(iso))
      .map((part) => [part.type, part.value]),
  )
}

/** "Wed 2 Dec · 20:00": an instant on the wall clock of a time zone. */
export function absoluteTime(iso: string, timeZone: string): string {
  if (Number.isNaN(Date.parse(iso))) return ''
  const p = partsIn(iso, timeZone)
  return `${p.weekday} ${p.day} ${p.month} · ${p.hour}:${p.minute}`
}

/** "Thu 3 Dec": the day an instant falls on in a time zone. */
export function onceDateText(iso: string, timeZone: string): string {
  if (Number.isNaN(Date.parse(iso))) return ''
  const p = partsIn(iso, timeZone)
  return `${p.weekday} ${p.day} ${p.month}`
}

/**
 * "in 12 min", "in 11h 30m", "tomorrow", "in 3 days"; "now" once the time has come. `now` is in milliseconds.
 * Days past the first are counted on the calendar of `timeZone`, so a Thursday evening is "tomorrow" on Wednesday.
 */
export function relativeIn(iso: string, now: number, timeZone = 'UTC'): string {
  const target = Date.parse(iso)
  if (Number.isNaN(target)) return ''
  const minutes = Math.round((target - now) / 60_000)
  if (minutes <= 0) return 'now'
  if (minutes < 60) return `in ${minutes} min`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `in ${hours}h${minutes % 60 ? ` ${minutes % 60}m` : ''}`
  const midnight = (instant: string) => Date.parse(`${zonedParts(instant, timeZone).date}T00:00:00Z`)
  const days = Math.round((midnight(iso) - midnight(new Date(now).toISOString())) / 86_400_000)
  return days <= 1 ? 'tomorrow' : `in ${days} days`
}

/** "DL" for "Dana Levi": the first letter of the first two words. */
export function initials(name: string): string {
  const letters = name.trim().split(/\s+/).filter(Boolean).slice(0, 2).map((word) => word.charAt(0).toUpperCase())
  return letters.length === 0 ? '?' : letters.join('')
}

export interface Timing {
  kind: 'once' | 'weekly'
  weekdays: number[]
  /** HH:MM on the zone's wall clock; weekly only. */
  time: string
  /** The instant of a one-off. */
  onceAt: string | null
  timezone: string
}

/**
 * The next `count` times a schedule comes due after `now` (milliseconds), as ISO instants. A weekly schedule is read on the
 * wall clock of its own zone, looking ahead a little over two weeks; a one-off gives its time only while it is ahead.
 */
export function upcomingRuns(timing: Timing, now: number, count: number): string[] {
  if (timing.kind === 'once') {
    return timing.onceAt !== null && Date.parse(timing.onceAt) > now ? [timing.onceAt] : []
  }
  if (timing.weekdays.length === 0) return []
  const today = /^(\d{4})-(\d{2})-(\d{2})$/.exec(zonedParts(new Date(now).toISOString(), timing.timezone).date)
  if (!today) return []
  const runs: string[] = []
  for (let offset = 0; offset < 15 && runs.length < count; offset++) {
    const day = new Date(Date.UTC(Number(today[1]), Number(today[2]) - 1, Number(today[3]) + offset))
    if (!timing.weekdays.includes(day.getUTCDay())) continue
    const instant = zonedInstant(day.toISOString().slice(0, 10), timing.time, timing.timezone)
    if (instant !== '' && Date.parse(instant) > now) runs.push(instant)
  }
  return runs
}
