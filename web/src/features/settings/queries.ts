import { useApiGet, useApiMutation } from '../../api/hooks'
import type { GeneralSettings, HelmSettings, TerragruntSettings, WeekStart } from '../../api/types'

/** What PUT /api/v1/settings/terragrunt takes: the stored settings without who and when saved. */
export type TerragruntSettingsInput = Omit<TerragruntSettings, 'updated_at' | 'updated_by'>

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

export const terragruntKey = ['settings', 'terragrunt'] as const

/** GET /api/v1/settings/terragrunt: the image, run locations, timeouts and plan retention Terragrunt steps use (manage_connections). */
export function useTerragruntSettings() {
  return useApiGet<TerragruntSettings>(terragruntKey, '/api/v1/settings/terragrunt')
}

/** PUT /api/v1/settings/terragrunt (manage_connections); the answer is the stored settings. */
export function useSaveTerragruntSettings() {
  return useApiMutation<TerragruntSettings, TerragruntSettingsInput>('PUT', '/api/v1/settings/terragrunt', {
    invalidate: [terragruntKey],
  })
}

/** What PUT /api/v1/settings/helm takes: the stored settings without who and when saved. */
export type HelmSettingsInput = Omit<HelmSettings, 'updated_at' | 'updated_by'>

export const helmKey = ['settings', 'helm'] as const

/** GET /api/v1/settings/helm: the image, versions, clusters and timeouts Helm steps use (manage_connections). */
export function useHelmSettings() {
  return useApiGet<HelmSettings>(helmKey, '/api/v1/settings/helm')
}

/** PUT /api/v1/settings/helm (manage_connections); the answer is the stored settings. */
export function useSaveHelmSettings() {
  return useApiMutation<HelmSettings, HelmSettingsInput>('PUT', '/api/v1/settings/helm', { invalidate: [helmKey] })
}
