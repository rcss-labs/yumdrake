import { useApiGet, useApiMutation } from '../../api/hooks'
import type { Trigger, TriggerDetail, TriggersResponse } from '../../api/types'

export const triggersKey = ['triggers']

const base = (job: string) => `/api/v1/jobs/${encodeURIComponent(job)}/triggers`

/** GET /api/v1/jobs/{id}/triggers: the triggers of the job's file and whether each is switched on. */
export function useTriggers(job: string) {
  return useApiGet<TriggersResponse>([...triggersKey, job], base(job))
}

/** GET /api/v1/jobs/{id}/triggers/{name}: one trigger with its last 20 firings. */
export function useTrigger(job: string, name: string, enabled: boolean) {
  return useApiGet<TriggerDetail>([...triggersKey, job, name], `${base(job)}/${encodeURIComponent(name)}`, { enabled })
}

export type TriggerAction = 'enable' | 'disable' | 'pause' | 'resume'

/** POST .../triggers/{name}/{action}. A 409 or 422 carries the reason in `message`. */
export function useTriggerAction(job: string, action: TriggerAction) {
  return useApiMutation<TriggerDetail, Trigger>('POST', (trigger) => `${base(job)}/${encodeURIComponent(trigger.name)}/${action}`, {
    invalidate: [triggersKey],
  })
}
