import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { useApiGet } from '../../api/hooks'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import type { Overview, RunState, RunSummary, RunsResponse } from '../../api/types'
import { runsPath } from '../runs/queries'

/** The overview for one label ("" = every environment) and a period in days. Keeps the old numbers while a new filter loads. */
export function useOverview(label: string, days: number) {
  const query = new URLSearchParams({ days: String(days) })
  if (label !== '') query.set('label', label)
  return useApiGet<Overview>(['analytics', 'overview', label, days], `/api/v1/analytics/overview?${query.toString()}`, {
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
async function readRuns(states: RunState[], done: (page: RunSummary[]) => boolean): Promise<RunSummary[]> {
  const runs: RunSummary[] = []
  let before: number | undefined
  for (;;) {
    const page = await api<RunsResponse>('GET', runsPath({ state: states, limit: pageSize, before }))
    runs.push(...page.runs)
    if (page.next_before === null || done(page.runs)) return runs
    before = page.next_before
  }
}

/** Every run that is running or being cancelled, newest first, refreshed every 5 seconds. */
export function useRunningRuns() {
  return useQuery<RunSummary[], ApiError>({
    queryKey: ['runs', 'overview', 'running'],
    queryFn: () => readRuns(runningStates, () => false),
    refetchInterval: refreshMs,
  })
}

/** The recent runs that ended badly or succeeded: pages back until a page ends before the 30-minute window. */
export function useFinishedRuns() {
  return useQuery<RunSummary[], ApiError>({
    queryKey: ['runs', 'overview', 'finished'],
    queryFn: () =>
      readRuns(attentionStates, (page) => {
        const oldest = page[page.length - 1]
        return oldest === undefined || Date.now() - Date.parse(endedAt(oldest)) > attentionWindowMs
      }),
    refetchInterval: refreshMs,
  })
}

export const historySize = 30
const maxHistoryPages = 10

/** When the run started, else when it was created: the order of the job history. */
export const startedOrCreated = (run: RunSummary): string => run.started_at ?? run.created_at

/**
 * The 30 newest runs of any state for a label ("" = all). The API has no label filter, so with a label it
 * pages back (100 a page, at most 10 pages) until 30 runs of that label are found.
 */
export function useRecentRuns(label: string) {
  return useQuery<RunSummary[], ApiError>({
    queryKey: ['runs', 'overview', 'history', label],
    queryFn: async () => {
      const found: RunSummary[] = []
      let before: number | undefined
      for (let pages = 0; pages < maxHistoryPages; pages++) {
        const page = await api<RunsResponse>('GET', runsPath({ limit: label === '' ? historySize : pageSize, before }))
        found.push(...page.runs.filter((run) => label === '' || run.label === label))
        if (page.next_before === null || found.length >= historySize || label === '') break
        before = page.next_before
      }
      return found.sort((a, b) => Date.parse(startedOrCreated(b)) - Date.parse(startedOrCreated(a))).slice(0, historySize)
    },
    refetchInterval: refreshMs,
  })
}
