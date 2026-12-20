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

/** PUT the person's rating of one answer: 1 helpful, -1 not helpful, null takes it back. */
export function useRateAnswer(requestId: string | undefined) {
  return useMutation<void, ApiError, 1 | -1 | null>({
    mutationFn: (feedback) => api<void>('PUT', `/api/v1/assistant/requests/${requestId}/feedback`, { feedback }),
  })
}

/** POST that the person opened a card to review it; the server keeps the first time. */
export function useMarkCardOpened(cardId: string) {
  return useMutation<void, ApiError>({
    mutationFn: () => api<void>('POST', `/api/v1/assistant/cards/${cardId}/opened`),
  })
}
