import { useApiMutation } from '../../api/hooks'
import type { CreateRunRequest, RunDetail } from '../../api/types'
import { runsKey } from '../runs/queries'

/** POST /api/v1/jobs/{id}/runs. The Run tab sends start: true, so the run starts once its plan is ready. A 422 carries `error.problems`. */
export function useCreateRun(jobId: string) {
  return useApiMutation<RunDetail, CreateRunRequest>('POST', `/api/v1/jobs/${encodeURIComponent(jobId)}/runs`, { invalidate: [runsKey] })
}
