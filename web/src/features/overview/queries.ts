import { keepPreviousData } from '@tanstack/react-query'
import { useApiGet } from '../../api/hooks'
import type { Overview, RunState } from '../../api/types'
import { useRuns } from '../runs/queries'

/** The overview for one label ("" = every environment) and a period in days. Keeps the old numbers while a new filter loads. */
export function useOverview(label: string, days: number) {
  const query = new URLSearchParams({ days: String(days) })
  if (label !== '') query.set('label', label)
  return useApiGet<Overview>(['analytics', 'overview', label, days], `/api/v1/analytics/overview?${query.toString()}`, {
    placeholderData: keepPreviousData,
  })
}

const refreshMs = 5000
const runningStates: RunState[] = ['running', 'cancelling']
// Succeeded runs come along so a later success can clear a failure; the newest 200 cover the 30-minute window.
const attentionStates: RunState[] = ['failed', 'partially_succeeded', 'cancelled', 'needs_reconciliation', 'succeeded']

/** The runs that are running or being cancelled, newest first, refreshed every 5 seconds. */
export function useRunningRuns() {
  return useRuns({ state: runningStates, limit: 200 }, { refetchInterval: refreshMs })
}

/** The newest runs that ended badly or succeeded, refreshed every 5 seconds. */
export function useFinishedRuns() {
  return useRuns({ state: attentionStates, limit: 200 }, { refetchInterval: refreshMs })
}
