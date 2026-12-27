import { keepPreviousData } from '@tanstack/react-query'
// The GET queries of the run screens, with fixed keys so a mutation can invalidate exactly what it changed.
// Mutations (start, cancel, approve, ...) are written by the screen that owns the button.
import type { QueryKey } from '@tanstack/react-query'
import { useApiGet } from '../../api/hooks'
import type {
  ApprovalsResponse,
  FreezesResponse,
  JobConfigBranches,
  JobVersions,
  Plan,
  RunsFilter,
  RunsFilterValues,
  RunsResponse,
  SlackSettings,
} from '../../api/types'

export const runsKey = ['runs'] as const
export const runsListKey = (filter: RunsFilter): QueryKey => ['runs', 'list', filter]
export const runPlanKey = (runId: number | string): QueryKey => ['runs', 'plan', String(runId)]
export const jobVersionsKey = (jobId: string, environment: string): QueryKey => ['job-versions', jobId, environment]
export const jobConfigBranchesKey = (jobId: string, environment: string): QueryKey => ['job-config-branches', jobId, environment]
export const approvalsKey = ['approvals'] as const
export const freezesKey = ['freezes'] as const
export const slackKey = ['admin', 'slack'] as const

/** "/api/v1/runs?job=3&state=failed&state=cancelled": the filters that are set, in a fixed order. */
export function runsPath(filter: RunsFilter = {}): string {
  const params = new URLSearchParams()
  const each = (name: string, value: string | number | (string | number)[] | undefined) => {
    for (const one of Array.isArray(value) ? value : value === undefined ? [] : [value]) if (one !== '') params.append(name, String(one))
  }
  each('job', filter.job)
  each('environment', filter.environment)
  each('label', filter.label)
  each('by', filter.by)
  if (filter.q) params.set('q', filter.q)
  each('state', filter.state)
  if (filter.sort) params.set('sort', filter.sort)
  if (filter.dir) params.set('dir', filter.dir)
  if (filter.before !== undefined) params.set('before', String(filter.before))
  if (filter.offset !== undefined) params.set('offset', String(filter.offset))
  if (filter.limit !== undefined) params.set('limit', String(filter.limit))
  if (filter.total) params.set('total', '1')
  const query = params.toString()
  return query === '' ? '/api/v1/runs' : `/api/v1/runs?${query}`
}

interface QueryOptions {
  enabled?: boolean
  /** Keep showing the previous key's data while a new key loads (isPlaceholderData is then true). */
  keepPrevious?: boolean
  /** Milliseconds between refreshes; leave out to refresh only when something invalidates the query. */
  refetchInterval?: number
}

/** GET /api/v1/runs with the filters (the newest runs first; `next_before` pages back). */
export function useRuns(filter: RunsFilter = {}, options: QueryOptions = {}) {
  return useApiGet<RunsResponse>(runsListKey(filter), runsPath(filter), options)
}

/** GET /api/v1/runs/filters: the environments, labels, jobs and people that occur in runs. */
export function useRunFilterValues() {
  return useApiGet<RunsFilterValues>(['runs', 'filters'], '/api/v1/runs/filters')
}

/** GET /api/v1/runs/{id}/plan: the redacted manifest. 404 until the run has been planned. */
export function useRunPlan(runId: number | string, options: QueryOptions = {}) {
  return useApiGet<Plan>(runPlanKey(runId), `/api/v1/runs/${runId}/plan`, options)
}

/** A map Go sent as null (a nil map) is empty; the client's list rule has already turned some of those into []. */
const mapOrEmpty = <T>(value: Record<string, T> | null | undefined | T[]): Record<string, T> =>
  value === null || value === undefined || Array.isArray(value) ? {} : value

/** The versions response with every null map or list made empty, so the screens never test `in` on null. Keeps requires_notes, and each version's requires verdict rides along inside its service list. */
function normaliseVersions(data: JobVersions): JobVersions {
  const groups = Object.fromEntries(
    Object.entries(mapOrEmpty(data.groups)).map(([id, group]) => [
      id,
      { common: group.common ?? [], services: mapOrEmpty(group.services), unavailable: mapOrEmpty(group.unavailable) },
    ]),
  )
  return { groups, requires_notes: data.requires_notes ?? [] }
}

/** GET /api/v1/jobs/{id}/versions?environment=: what each group's services can be deployed at. Waits for an environment. */
export function useJobVersions(jobId: string, environment: string, options: QueryOptions = {}) {
  return useApiGet<JobVersions>(
    jobVersionsKey(jobId, environment),
    `/api/v1/jobs/${encodeURIComponent(jobId)}/versions?environment=${encodeURIComponent(environment)}`,
    {
      enabled: environment !== '' && (options.enabled ?? true),
      refetchInterval: options.refetchInterval,
      placeholderData: options.keepPrevious ? keepPreviousData : undefined,
      select: normaliseVersions,
    },
  )
}

/** GET /api/v1/jobs/{id}/config-branches?environment=: the env-config branches each group's env files can be read from. Waits for an environment. */
export function useJobConfigBranches(jobId: string, environment: string, options: QueryOptions = {}) {
  return useApiGet<JobConfigBranches>(
    jobConfigBranchesKey(jobId, environment),
    `/api/v1/jobs/${encodeURIComponent(jobId)}/config-branches?environment=${encodeURIComponent(environment)}`,
    {
      enabled: environment !== '' && (options.enabled ?? true),
      placeholderData: options.keepPrevious ? keepPreviousData : undefined,
      select: (data) => ({ groups: (data.groups ?? []).map((group) => ({ group: group.group, repos: (group.repos ?? []).map((repo) => ({ ...repo, branches: repo.branches ?? [] })) })) }),
    },
  )
}

/** GET /api/v1/approvals: runs waiting for a decision, with whether the signed-in person may make it. */
export function useApprovals(options: QueryOptions = {}) {
  return useApiGet<ApprovalsResponse>(approvalsKey, '/api/v1/approvals', options)
}

/** GET /api/v1/freezes: the active freezes and the recently ended ones. */
export function useFreezes(options: QueryOptions = {}) {
  return useApiGet<FreezesResponse>(freezesKey, '/api/v1/freezes', options)
}

/** GET /api/v1/admin/slack (manage_connections): pass `enabled: false` for anyone without it. */
export function useSlack(options: QueryOptions = {}) {
  return useApiGet<SlackSettings>(slackKey, '/api/v1/admin/slack', options)
}
