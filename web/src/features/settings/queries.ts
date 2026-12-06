import { useApiGet, useApiMutation } from '../../api/hooks'
import type { GeneralSettings, WeekStart } from '../../api/types'

export const generalKey = ['settings', 'general'] as const

/** GET /api/v1/settings/general: the instance's first day of the week, default time zone and Add job defaults, for any signed-in person. */
export function useGeneralSettings() {
  return useApiGet<GeneralSettings>(generalKey, '/api/v1/settings/general')
}

/** PUT /api/v1/settings/general (manage_connections). */
export function useSaveGeneralSettings() {
  return useApiMutation<GeneralSettings, GeneralSettings>('PUT', '/api/v1/settings/general', { invalidate: [generalKey] })
}

/** The first day of the week; Sunday until the setting has loaded. */
export function useWeekStart(): WeekStart {
  return useGeneralSettings().data?.week_start ?? 'sunday'
}
