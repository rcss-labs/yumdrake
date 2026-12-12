// Time formatting shared by the run page's progress view and the timeline.

/** "42s", "3m 05s" or "2h 07m". */
export function duration(seconds: number): string {
  if (seconds < 60) return `${seconds}s`
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) return `${minutes}m ${String(seconds % 60).padStart(2, '0')}s`
  return `${Math.floor(minutes / 60)}h ${String(minutes % 60).padStart(2, '0')}m`
}

const pad = (value: number) => String(value).padStart(2, '0')

/** HH:MM:SS in local time for epoch milliseconds. */
export function clockOf(ms: number): string {
  const date = new Date(ms)
  return `${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`
}
