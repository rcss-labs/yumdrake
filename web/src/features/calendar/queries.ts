import { useApiGet } from '../../api/hooks'
import type { CalendarResponse } from '../../api/types'

export const calendarKey = ['calendar']

export interface CalendarQuery {
  /** ISO times; the range is [from, to). */
  from: string
  to: string
  environment?: string
  label?: string
}

export function calendarPath(query: CalendarQuery): string {
  const params = new URLSearchParams({ from: query.from, to: query.to })
  if (query.environment) params.set('environment', query.environment)
  if (query.label) params.set('label', query.label)
  return `/api/v1/calendar?${params.toString()}`
}

/** GET /api/v1/calendar: the freezes, schedule occurrences and runs of one range. */
export function useCalendar(query: CalendarQuery) {
  return useApiGet<CalendarResponse>([...calendarKey, query], calendarPath(query))
}
