import { useApiGet, useApiMutation } from '../../api/hooks'
import type {
  AssistantAdminView,
  AssistantChangesView,
  AssistantPrices,
  AssistantSettings,
  AssistantStatus,
  AssistantTestRequest,
} from '../../api/types'

export const assistantKeys = {
  status: ['assistant', 'status'] as const,
  admin: ['assistant', 'admin'] as const,
  conversations: ['assistant', 'conversations'] as const,
  changes: ['assistant', 'changes'] as const,
}

/** Read by the shell on every page, so it is kept for a minute and never retried. */
export function useAssistantStatus() {
  return useApiGet<AssistantStatus>(assistantKeys.status, '/api/v1/assistant/status', { staleTime: 60_000, retry: false })
}

export function useAssistantAdmin() {
  return useApiGet<AssistantAdminView>(assistantKeys.admin, '/api/v1/admin/assistant')
}

export function useSaveAssistantSettings() {
  return useApiMutation<AssistantSettings, AssistantSettings>('PUT', '/api/v1/admin/assistant', {
    invalidate: [assistantKeys.admin, assistantKeys.status, assistantKeys.changes, ['assistant', 'usage']],
  })
}

export function useTestAssistant() {
  return useApiMutation<{ ok: boolean; reply?: string; error?: string }, AssistantTestRequest>('POST', '/api/v1/admin/assistant/test')
}

/** The latest saves of the settings that changed something, for the side panel. */
export function useAssistantChanges() {
  return useApiGet<AssistantChangesView>(assistantKeys.changes, '/api/v1/admin/assistant/changes?limit=5')
}

/** "Check now": the server looks both models' prices up again; the admin view then shows them. */
export function useRefreshAssistantPrices() {
  return useApiMutation<AssistantPrices, void>('POST', '/api/v1/admin/assistant/prices/refresh', {
    invalidate: [assistantKeys.admin, ['assistant', 'usage']],
  })
}
