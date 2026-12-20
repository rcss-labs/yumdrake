// When the allowance resets. The server sends the time in the installation's zone (RFC 3339 with its offset), so the
// clock and the date are read from the text; only the time left is computed, and that does not depend on a zone.

/** "00:00": the clock time of the reset, in the installation's zone. */
export function resetClock(iso: string): string {
  return iso.slice(11, 16)
}

/** "January 1": the day of the reset, in the installation's zone. */
export function resetDate(iso: string): string {
  const [year, month, day] = iso.slice(0, 10).split('-').map(Number)
  return new Date(Date.UTC(year ?? 1970, (month ?? 1) - 1, day ?? 1)).toLocaleDateString('en-US', {
    month: 'long',
    day: 'numeric',
    timeZone: 'UTC',
  })
}

/** "9 h 58 m" or "40 m": the time from now to the reset, at least a minute. */
export function resetIn(iso: string, now: number): string {
  const minutes = Math.max(1, Math.ceil((Date.parse(iso) - now) / 60_000))
  const hours = Math.floor(minutes / 60)
  return hours > 0 ? `${hours} h ${minutes % 60} m` : `${minutes} m`
}
