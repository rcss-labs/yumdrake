import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import { useApiGet } from '../../api/hooks'
import type { AdminTokensResponse } from '../../api/types'

export const adminTokensKey = ['admin', 'tokens']

export function useAdminTokens() {
  return useApiGet<AdminTokensResponse>(adminTokensKey, '/api/v1/admin/tokens')
}

/** DELETE any user's token by id; the id is only in the path. The list is fetched again afterwards. */
export function useRevokeAnyToken() {
  const queryClient = useQueryClient()
  return useMutation<void, ApiError, number>({
    mutationFn: (id) => api<void>('DELETE', `/api/v1/admin/tokens/${id}`),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: adminTokensKey }),
  })
}
