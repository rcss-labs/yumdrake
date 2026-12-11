import { useInfiniteQuery } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import { useApiGet } from '../../api/hooks'
import type {
  AssistantActivityItem,
  AssistantActivityView,
  AssistantOutcome,
  AssistantSubjectUsageView,
  AssistantUsagePeriodKey,
  AssistantUsageView,
} from '../../api/types'

export const ACTIVITY_PAGE_SIZE = 50

export const usageKeys = {
  usage: (period: AssistantUsagePeriodKey) => ['assistant', 'usage', period] as const,
  subject: (kind: 'people' | 'groups', id: number, period: AssistantUsagePeriodKey) =>
    ['assistant', 'usage', kind, id, period] as const,
  activity: (filter: ActivityFilter) => ['assistant', 'activity', filter.period, filter.outcome, filter.userId] as const,
}

/** What the activity list shows: outcome '' and userId 0 mean any. */
export interface ActivityFilter {
  period: AssistantUsagePeriodKey
  outcome: AssistantOutcome | ''
  userId: number
}

export function activityQuery(filter: ActivityFilter): string {
  const params = new URLSearchParams({ period: filter.period })
  if (filter.outcome !== '') params.set('outcome', filter.outcome)
  if (filter.userId !== 0) params.set('user', String(filter.userId))
  return params.toString()
}

export function useAssistantUsage(period: AssistantUsagePeriodKey, options: { enabled?: boolean } = {}) {
  return useApiGet<AssistantUsageView>(usageKeys.usage(period), `/api/v1/admin/assistant/usage?period=${period}`, options)
}

/** One person's or one group's days and tasks; disabled while id is 0. */
export function useAssistantSubjectUsage(kind: 'people' | 'groups', id: number, period: AssistantUsagePeriodKey) {
  return useApiGet<AssistantSubjectUsageView>(
    usageKeys.subject(kind, id, period),
    `/api/v1/admin/assistant/usage/${kind}/${id}?period=${period}`,
    { enabled: id !== 0 },
  )
}

// Pages are requested with before=<next of the last page>; next is '' on the last page.
export function useAssistantActivity(filter: ActivityFilter) {
  return useInfiniteQuery<AssistantActivityView, ApiError, { items: AssistantActivityItem[] }, readonly unknown[], string>({
    queryKey: usageKeys.activity(filter),
    initialPageParam: '',
    queryFn: ({ pageParam }) =>
      api<AssistantActivityView>(
        'GET',
        `/api/v1/admin/assistant/activity?${activityQuery(filter)}&limit=${ACTIVITY_PAGE_SIZE}${pageParam === '' ? '' : `&before=${encodeURIComponent(pageParam)}`}`,
      ),
    getNextPageParam: (last) => (last.next === '' ? undefined : last.next),
    select: (data) => ({ items: data.pages.flatMap((page) => page.items) }),
  })
}

/** The link of the activity CSV for the same filter. */
export function activityCsvHref(filter: ActivityFilter): string {
  return `/api/v1/admin/assistant/activity.csv?${activityQuery(filter)}`
}
