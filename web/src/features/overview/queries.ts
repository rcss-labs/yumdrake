import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { useApiGet } from '../../api/hooks'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import type { Overview, RunState, RunSummary, RunsFilter, RunsResponse } from '../../api/types'
import { runsPath } from '../runs/queries'
import { statesOfStatuses } from '../runs/runFilters'

/** What the filter bar chose, as the server wants it: the same for the overview figures and for the three tables of runs. */
export interface OverviewFilter {
  labels: string[]
  environments: string[]
  /** Job source ids. */
  jobs: number[]
  /** User ids. */
  people: number[]
  /** The states of the chosen statuses; empty for every state. */
  states: RunState[]
}

export const noOverviewFilter: OverviewFilter = { labels: [], environments: [], jobs: [], people: [], states: [] }

const positive = (values: string[] | undefined) => (values ?? []).map(Number).filter((value) => Number.isInteger(value) && value > 0)

/** The filter bar's choices (by field key) as an overview filter. */
export function overviewFilterOf(chosen: Record<string, string[]>): OverviewFilter {
  return {
    labels: chosen.label ?? [],
    environments: chosen.environment ?? [],
    jobs: positive(chosen.job),
    people: positive(chosen.by),
    states: statesOfStatuses(chosen.status),
  }
}

/** The part of a runs request that narrows by who, where and what, without the states. */
const runsScope = (filter: OverviewFilter): RunsFilter => ({
  ...(filter.jobs.length > 0 ? { job: filter.jobs } : {}),
  ...(filter.environments.length > 0 ? { environment: filter.environments } : {}),
  ...(filter.labels.length > 0 ? { label: filter.labels } : {}),
  ...(filter.people.length > 0 ? { by: filter.people } : {}),
})

/** Only the job and the environment: they decide which later run clears a failure, so no one else's success may be left out. */
const ruleScope = (filter: OverviewFilter): RunsFilter => ({
  ...(filter.jobs.length > 0 ? { job: filter.jobs } : {}),
  ...(filter.environments.length > 0 ? { environment: filter.environments } : {}),
})

/** The overview for a filter and a period in days. Keeps the old numbers while a new filter loads. */
export function useOverview(filter: OverviewFilter, days: number) {
  const query = new URLSearchParams({ days: String(days) })
  for (const label of filter.labels) query.append('label', label)
  for (const environment of filter.environments) query.append('environment', environment)
  for (const job of filter.jobs) query.append('job', String(job))
  for (const person of filter.people) query.append('by', String(person))
  for (const state of filter.states) query.append('state', state)
  return useApiGet<Overview>(['analytics', 'overview', filter, days], `/api/v1/analytics/overview?${query.toString()}`, {
    placeholderData: keepPreviousData,
  })
}

const refreshMs = 5000
const pageSize = 100 // the API's cap on one page of runs
export const attentionWindowMs = 30 * 60 * 1000
const runningStates: RunState[] = ['running', 'cancelling']
// Succeeded runs come along so a later success can clear a failure.
const attentionStates: RunState[] = ['failed', 'partially_succeeded', 'cancelled', 'needs_reconciliation', 'succeeded']

/** When the run ended: needs reconciliation has no end, so the time it entered that state counts. */
export function endedAt(run: RunSummary): string {
  if (run.state === 'needs_reconciliation') return run.state_changed_at
  return run.finished_at ?? run.state_changed_at
}

/** Pages through the runs list (newest first, 100 a page) until `done` says the page just read was the last one needed. */
async function readRuns(scope: RunsFilter, states: RunState[], done: (page: RunSummary[]) => boolean): Promise<RunSummary[]> {
  const runs: RunSummary[] = []
  let before: number | undefined
  for (;;) {
    const page = await api<RunsResponse>('GET', runsPath({ ...scope, state: states, limit: pageSize, before }))
    runs.push(...page.runs)
    if (page.next_before === null || done(page.runs)) return runs
    before = page.next_before
  }
}

/** Every run that is running or being cancelled and fits the filter, newest first, refreshed every 5 seconds. */
export function useRunningRuns(filter: OverviewFilter) {
  // A status filter narrows the running states; with no running state left there is nothing to ask for.
  const states = filter.states.length === 0 ? runningStates : runningStates.filter((state) => filter.states.includes(state))
  return useQuery<RunSummary[], ApiError>({
    queryKey: ['runs', 'overview', 'running', filter],
    queryFn: () => (states.length === 0 ? Promise.resolve([]) : readRuns(runsScope(filter), states, () => false)),
    refetchInterval: refreshMs,
  })
}

/**
 * The recent runs that ended badly or succeeded: pages back until a page ends before the 30-minute window.
 * Only the job and the environment are sent: a later success, by anyone, under any label or status, clears a failure,
 * so the page applies the people, the labels and the status to the rows after that rule.
 */
export function useFinishedRuns(filter: OverviewFilter) {
  return useQuery<RunSummary[], ApiError>({
    queryKey: ['runs', 'overview', 'finished', ruleScope(filter)],
    queryFn: () =>
      readRuns(ruleScope(filter), attentionStates, (page) => {
        const oldest = page[page.length - 1]
        return oldest === undefined || Date.now() - Date.parse(endedAt(oldest)) > attentionWindowMs
      }),
    refetchInterval: refreshMs,
  })
}

export const historySize = 30

/** When the run started, else when it was created: the order of the job history. */
export const startedOrCreated = (run: RunSummary): string => run.started_at ?? run.created_at

/** The 30 newest runs of any state that fit the filter, ordered by when they started. */
export function useRecentRuns(filter: OverviewFilter) {
  return useQuery<RunSummary[], ApiError>({
    queryKey: ['runs', 'overview', 'history', filter],
    queryFn: async () => {
      const page = await api<RunsResponse>('GET', runsPath({ ...runsScope(filter), state: filter.states, limit: historySize }))
      return page.runs.sort((a, b) => Date.parse(startedOrCreated(b)) - Date.parse(startedOrCreated(a)))
    },
    refetchInterval: refreshMs,
  })
}
