// Approvals asked for in the middle of a run: the GET queries the run page and the approvals page show, and the decision write.
import { useMutation, useQueryClient } from '@tanstack/react-query'
import type { QueryKey } from '@tanstack/react-query'
import { useApiGet } from '../../api/hooks'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import type { StepApproval } from '../../api/types'
import { approvalsKey, runsKey } from '../runs/queries'

export interface StepApprovalsResponse {
  step_approvals: StepApproval[]
}

/** A run's step approvals refresh this often while the run is not final, the same as the system health. */
export const stepApprovalsRefreshMs = 15_000

export const runStepApprovalsKey = (runId: number | string): QueryKey => ['step-approvals', 'run', String(runId)]
export const openStepApprovalsKey: QueryKey = ['step-approvals', 'open']

/** Only web links open from a card: http, https or a path on this site. Anything else (javascript:, data:, a path starting `/\`) is not shown. */
export function safeLink(link: string): string | undefined {
  const trimmed = link.trim()
  if (/^https?:\/\//i.test(trimmed)) return trimmed
  if (trimmed.startsWith('/') && !trimmed.startsWith('//') && !trimmed.startsWith('/\\')) return trimmed
  return undefined
}

// A nil list from the server is an empty one.
const withList = (data: StepApprovalsResponse): StepApprovalsResponse => ({ step_approvals: data.step_approvals ?? [] })

interface StepApprovalQueryOptions {
  /** Milliseconds between refreshes; leave out to refresh only when something invalidates the query. */
  refetchInterval?: number
}

/** GET /api/v1/runs/{id}/step-approvals: the approvals this run is waiting on or has had. */
export function useRunStepApprovals(runId: number, options: StepApprovalQueryOptions = {}) {
  return useApiGet<StepApprovalsResponse>(runStepApprovalsKey(runId), `/api/v1/runs/${runId}/step-approvals`, {
    refetchInterval: options.refetchInterval,
    select: withList,
  })
}

/** GET /api/v1/step-approvals: every open step approval across runs, with whether the signed-in person may decide it. */
export function useOpenStepApprovals(options: StepApprovalQueryOptions = {}) {
  return useApiGet<StepApprovalsResponse>(openStepApprovalsKey, '/api/v1/step-approvals', {
    refetchInterval: options.refetchInterval,
    select: withList,
  })
}

export interface DecideStepApprovalVariables {
  id: number
  runId: number
  decision: 'approve' | 'reject'
  comment: string
}

/**
 * POST /api/v1/step-approvals/{id}/approve or /reject with { comment }. Either outcome refreshes the run's step
 * approvals, the open list, the run and the approvals page. `useApiMutation` is not used because its body
 * would carry the id and decision too; the server only takes the comment.
 */
export function useDecideStepApproval() {
  const queryClient = useQueryClient()
  return useMutation<void, ApiError, DecideStepApprovalVariables>({
    mutationFn: async ({ id, decision, comment }) => {
      await api<undefined>('POST', `/api/v1/step-approvals/${id}/${decision}`, { comment })
    },
    // Settled, not success: a refused decision (409) also means the card on screen is stale.
    onSettled: async (_result, _error, { runId }) => {
      await Promise.all(
        [runStepApprovalsKey(runId), openStepApprovalsKey, runsKey, approvalsKey].map((queryKey) => queryClient.invalidateQueries({ queryKey })),
      )
    },
  })
}
