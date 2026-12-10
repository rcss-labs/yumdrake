import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import { useApiGet } from '../../api/hooks'
import type { AdminTokensResponse, ApiToken, CreatedToken, CreateTokenRequest, TokenPermissions } from '../../api/types'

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

/** PATCH a service account's token by id: the permissions are replaced whole. The list is fetched again afterwards. */
export function useUpdateAnyTokenPermissions() {
  const queryClient = useQueryClient()
  return useMutation<ApiToken, ApiError, { id: number } & TokenPermissions>({
    mutationFn: ({ id, ...permissions }) => api<ApiToken>('PATCH', `/api/v1/admin/tokens/${id}`, permissions),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: adminTokensKey }),
  })
}

/** POST a token for a service account. The result holds the one-time plaintext, so it is dropped from the cache at once. */
export function useCreateServiceToken() {
  const queryClient = useQueryClient()
  return useMutation<CreatedToken, ApiError, { userId: number } & CreateTokenRequest>({
    mutationFn: ({ userId, ...token }) => api<CreatedToken>('POST', `/api/v1/admin/users/${userId}/tokens`, token),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: adminTokensKey }),
    gcTime: 0,
  })
}
