import { useApiGet, useApiMutation } from '../../api/hooks'
import type { FoldersResponse, JobDetail, JobsResponse, RegisterJobRequest } from '../../api/types'

export const jobsKey = ['jobs']
export const foldersKey = ['folders']

export function useJobs() {
  return useApiGet<JobsResponse>(jobsKey, '/api/v1/jobs')
}

export function useFolders() {
  return useApiGet<FoldersResponse>(foldersKey, '/api/v1/folders')
}

export function useRegisterJob() {
  return useApiMutation<JobDetail, RegisterJobRequest>('POST', '/api/v1/jobs', { invalidate: [jobsKey] })
}

