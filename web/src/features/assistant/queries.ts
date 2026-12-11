import { useApiGet, useApiMutation } from '../../api/hooks'
import type { AssistantAdminView, AssistantSettings, AssistantStatus, AssistantTestRequest } from '../../api/types'

export const assistantKeys = {
  status: ['assistant', 'status'] as const,
  admin: ['assistant', 'admin'] as const,
  conversations: ['assistant', 'conversations'] as const,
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
    invalidate: [assistantKeys.admin, assistantKeys.status, ['assistant', 'usage']],
  })
}

export function useTestAssistant() {
  return useApiMutation<{ ok: boolean; reply?: string; error?: string }, AssistantTestRequest>('POST', '/api/v1/admin/assistant/test')
}
