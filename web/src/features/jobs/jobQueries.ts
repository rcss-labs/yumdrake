import { useQueryClient } from '@tanstack/react-query'
import { useLocation, useNavigate } from 'react-router-dom'
import { useApiGet, useApiMutation } from '../../api/hooks'
import type { JobDetail, RegisterJobRequest } from '../../api/types'

/** One job with its last good definition and the problems of the newest commit. */
export function useJob(id: string, enabled = true) {
  return useApiGet<JobDetail>(['jobs', id], `/api/v1/jobs/${encodeURIComponent(id)}`, { enabled })
}

/** Reads the job file from GitHub again; on success the job is shown from the answer and refetched. */
export function useSyncJob(id: string) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const location = useLocation()
  return useApiMutation<JobDetail>('POST', `/api/v1/jobs/${encodeURIComponent(id)}/sync`, {
    onSuccess: (job) => {
      queryClient.setQueryData(['jobs', job.job_id], job)
      if (job.job_id !== id) {
        // The file's `job:` line changed: the job lives at its new address, and the old one no longer names it.
        queryClient.removeQueries({ queryKey: ['jobs', id], exact: true })
        navigate({ pathname: `/jobs/${encodeURIComponent(job.job_id)}`, search: location.search }, { replace: true })
      }
    },
    // Marks the list and this job stale (a key prefix match), so the page refreshes from the server.
    invalidate: [['jobs']],
  })
}

/**
 * PUT /api/v1/jobs/{id}: points the job at another file. The answer is the job as read from the new file; when that
 * file names another job id, the job has a new address and the page follows it.
 */
export function useChangeJobSource(id: string) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const location = useLocation()
  return useApiMutation<JobDetail, RegisterJobRequest>('PUT', `/api/v1/jobs/${encodeURIComponent(id)}`, {
    onSuccess: (job) => {
      queryClient.setQueryData(['jobs', job.job_id], job)
      if (job.job_id !== id) {
        queryClient.removeQueries({ queryKey: ['jobs', id], exact: true })
        navigate({ pathname: `/jobs/${encodeURIComponent(job.job_id)}`, search: location.search }, { replace: true })
      }
    },
    invalidate: [['jobs']],
  })
}

/** DELETE /api/v1/jobs/{id}: removes the job with its schedules, triggers and every run. The lists that showed them are refetched. */
export function useDeleteJob(id: string) {
  return useApiMutation<void>('DELETE', `/api/v1/jobs/${encodeURIComponent(id)}`, {
    invalidate: [['jobs'], ['folders'], ['runs'], ['schedules']],
  })
}
