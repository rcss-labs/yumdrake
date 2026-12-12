import { useApiGet, useApiMutation } from '../../api/hooks'
import type { CalendarFeedCreated, CalendarFeedStatus, CalendarResponse } from '../../api/types'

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

export const calendarFeedKey = ['calendar-feed']

/** GET /api/v1/calendar/feed: whether the person has a feed link. */
export function useCalendarFeed() {
  return useApiGet<CalendarFeedStatus>(calendarFeedKey, '/api/v1/calendar/feed')
}

/** POST /api/v1/calendar/feed: make a new link (replacing the old one). */
export function useCreateCalendarFeed() {
  return useApiMutation<CalendarFeedCreated>('POST', '/api/v1/calendar/feed', {
    invalidate: [calendarFeedKey],
    // The result holds the one-time link: drop it from the mutation cache as soon as nothing observes it.
    gcTime: 0,
  })
}

/** DELETE /api/v1/calendar/feed: turn the link off. */
export function useRevokeCalendarFeed() {
  return useApiMutation('DELETE', '/api/v1/calendar/feed', { invalidate: [calendarFeedKey] })
}

/**
 * The link to subscribe to: the feed URL with the page's environment and label
 * filters as query parameters (each only when set).
 */
export function feedLink(url: string, environment: string, label: string): string {
  const params = new URLSearchParams()
  if (environment) params.set('environment', environment)
  if (label) params.set('label', label)
  const query = params.toString()
  return query === '' ? url : `${url}?${query}`
}
