import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import type { AssistantConversation, AssistantConversationSummary } from '../../api/types'

// Same key as assistantKeys.conversations in queries.ts (W2).
const conversationsKey = ['assistant', 'conversations'] as const

interface ConversationsResponse {
  conversations: AssistantConversationSummary[]
}

export function useConversations(enabled: boolean) {
  return useQuery<ConversationsResponse, ApiError, AssistantConversationSummary[]>({
    queryKey: conversationsKey,
    queryFn: () => api<ConversationsResponse>('GET', '/api/v1/assistant/conversations'),
    select: (data) => data.conversations,
    enabled,
  })
}

export function fetchConversation(id: string): Promise<AssistantConversation> {
  return api<AssistantConversation>('GET', `/api/v1/assistant/conversations/${id}`)
}

/** DELETE one of the person's conversations by id. The list is fetched again afterwards. */
export function useDeleteConversation() {
  const queryClient = useQueryClient()
  return useMutation<void, ApiError, string>({
    mutationFn: (id) => api<void>('DELETE', `/api/v1/assistant/conversations/${id}`),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: conversationsKey }),
  })
}
