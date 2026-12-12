// The writes of the run page. Each returns the run as the server now has it (a restore or re-run: the new run).
import type { ApproveRequest, CreateRunRequest, RerunRequest, RestoreRequest, RunDetail, StartRunRequest } from '../../api/types'
import { useApiMutation } from '../../api/hooks'
import { approvalsKey, runsKey } from './queries'

const invalidate = [runsKey, approvalsKey]
const runPath = (runId: number, action: string) => `/api/v1/runs/${runId}/${action}`

export const useStartRun = (runId: number) => useApiMutation<RunDetail, StartRunRequest>('POST', runPath(runId, 'start'), { invalidate })
/** Also what Discard calls. */
export const useCancelRun = (runId: number) => useApiMutation<RunDetail, void>('POST', runPath(runId, 'cancel'), { invalidate })
export const useApproveRun = (runId: number) => useApiMutation<RunDetail, ApproveRequest>('POST', runPath(runId, 'approve'), { invalidate })
export const useRejectRun = (runId: number) => useApiMutation<RunDetail, { comment?: string }>('POST', runPath(runId, 'reject'), { invalidate })
export const useRerunFailed = (runId: number) => useApiMutation<RunDetail, RerunRequest>('POST', runPath(runId, 'rerun-failed'), { invalidate })
export const useRestoreRun = (runId: number) => useApiMutation<RunDetail, RestoreRequest>('POST', runPath(runId, 'restore'), { invalidate })
/** Asks to start a run outside its change windows; the reason is shown to the second person. */
export const useAskEmergencyStart = (runId: number) =>
  useApiMutation<RunDetail, { reason: string }>('POST', runPath(runId, 'emergency-start'), { invalidate })
/** The second person's confirmation of the ask; the server refuses the person who asked. */
export const useConfirmEmergencyStart = (runId: number) =>
  useApiMutation<RunDetail, void>('POST', runPath(runId, 'emergency-start/confirm'), { invalidate })
export const useRunAgain = (jobId: string) =>
  useApiMutation<RunDetail, CreateRunRequest>('POST', `/api/v1/jobs/${encodeURIComponent(jobId)}/runs`, { invalidate })
