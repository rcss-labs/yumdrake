import { useApiGet, useApiMutation } from '../../api/hooks'
import type { SaveScheduleRequest, Schedule, ScheduleDetail, SchedulesResponse } from '../../api/types'

export const schedulesKey = ['schedules']

export interface ScheduleFilter {
  job?: string
  environment?: string
  owner?: string
  state?: string
}

export function schedulesPath(filter: ScheduleFilter = {}): string {
  const params = new URLSearchParams()
  for (const [name, value] of Object.entries(filter)) {
    if (value) params.set(name, value)
  }
  const query = params.toString()
  return query === '' ? '/api/v1/schedules' : `/api/v1/schedules?${query}`
}

/** GET /api/v1/schedules: every schedule, with whether the signed-in person may manage each. */
export function useSchedules(filter: ScheduleFilter = {}) {
  return useApiGet<SchedulesResponse>([...schedulesKey, 'list', filter], schedulesPath(filter))
}

/** GET /api/v1/schedules/{id}: one schedule and its last 50 firings. */
export function useSchedule(id: string) {
  return useApiGet<ScheduleDetail>([...schedulesKey, 'one', id], `/api/v1/schedules/${encodeURIComponent(id)}`)
}

/** POST /api/v1/schedules, or PUT /api/v1/schedules/{id} when `id` is given. A 422 carries the reason in `message`. */
export function useSaveSchedule(id?: number) {
  return useApiMutation<ScheduleDetail, SaveScheduleRequest>(id === undefined ? 'POST' : 'PUT', id === undefined ? '/api/v1/schedules' : `/api/v1/schedules/${id}`, {
    invalidate: [schedulesKey],
  })
}

export function usePauseSchedule() {
  return useApiMutation<ScheduleDetail, Schedule>('POST', (schedule) => `/api/v1/schedules/${schedule.id}/pause`, { invalidate: [schedulesKey] })
}

export function useResumeSchedule() {
  return useApiMutation<ScheduleDetail, Schedule>('POST', (schedule) => `/api/v1/schedules/${schedule.id}/resume`, { invalidate: [schedulesKey] })
}

export function useDeleteSchedule() {
  return useApiMutation<void, Schedule>('DELETE', (schedule) => `/api/v1/schedules/${schedule.id}`, { invalidate: [schedulesKey] })
}
