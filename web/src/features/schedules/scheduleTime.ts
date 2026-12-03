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
