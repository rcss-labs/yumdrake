import { keepPreviousData, useInfiniteQuery } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import type { AuditFilterValues, AuditResponse } from '../../api/types'
import { useApiGet } from '../../api/hooks'
import type { ListView } from '../../ui'

const PAGE_SIZE = 25

export interface AuditQuery {
  actors: string[]
  targetTypes: string[]
  q: string
  oldestFirst: boolean
}

export const auditQueryOf = (view: ListView, q: string): AuditQuery => ({
  actors: view.filters.actor ?? [],
  targetTypes: view.filters.target_type ?? [],
  q,
  oldestFirst: view.sort.direction === 'asc',
})

function auditPath(query: AuditQuery, cursor: number | null): string {
  const params = new URLSearchParams({ limit: String(PAGE_SIZE) })
  for (const actor of query.actors) params.append('actor', actor)
  for (const type of query.targetTypes) params.append('target_type', type)
  if (query.q !== '') params.set('q', query.q)
  params.set('dir', query.oldestFirst ? 'asc' : 'desc')
  if (cursor !== null) params.set(query.oldestFirst ? 'after' : 'before', String(cursor))
  return `/api/v1/admin/audit?${params.toString()}`
}

// Newest first pages with before=<id of the last entry shown>, oldest first with after=<id>; the server says when there are no more.
export function useAuditLog(query: AuditQuery) {
  return useInfiniteQuery<AuditResponse, ApiError, { entries: AuditResponse['entries']; total: number | undefined }, unknown[], number | null>({
    queryKey: ['admin', 'audit', 'pages', query],
    initialPageParam: null,
    queryFn: ({ pageParam }) => api<AuditResponse>('GET', auditPath(query, pageParam)),
    getNextPageParam: (last) => (query.oldestFirst ? last.next_after : last.next_before) ?? undefined,
    select: (data) => ({ entries: data.pages.flatMap((page) => page.entries), total: data.pages.at(-1)?.total }),
    placeholderData: keepPreviousData,
  })
}

/** GET /api/v1/admin/audit/filters: the actors and target types that occur in the log. */
export function useAuditFilterValues() {
  return useApiGet<AuditFilterValues>(['admin', 'audit', 'filters'], '/api/v1/admin/audit/filters')
}
