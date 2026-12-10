import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import { useApiGet, useApiMutation } from '../../api/hooks'
import type {
  ApiToken,
  CreatedToken,
  CreateTokenRequest,
  DeviceLoginConfirmRequest,
  DeviceLoginRequestInfo,
  TokenPermissions,
  TokensResponse,
} from '../../api/types'

export function useTokens() {
  return useApiGet<TokensResponse>(['tokens'], '/api/v1/tokens')
}

export function useCreateToken() {
  return useApiMutation<CreatedToken, CreateTokenRequest>('POST', '/api/v1/tokens', {
    invalidate: [['tokens']],
    // The result holds the one-time plaintext: drop it from the mutation cache as soon as nothing observes it.
    gcTime: 0,
  })
}

/** PATCH one of the person's own tokens: the permissions are replaced whole. */
export function useUpdateTokenPermissions() {
  const queryClient = useQueryClient()
  return useMutation<ApiToken, ApiError, { id: number } & TokenPermissions>({
    mutationFn: ({ id, ...permissions }) => api<ApiToken>('PATCH', `/api/v1/tokens/${id}`, permissions),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['tokens'] }),
  })
}

/** DELETE one token by id; the id is only in the path, no body is sent. */
export function useRevokeToken() {
  const queryClient = useQueryClient()
  return useMutation<void, ApiError, number>({
    mutationFn: (id) => api<void>('DELETE', `/api/v1/tokens/${id}`),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['tokens'] }),
  })
}

/**
 * Asks who started the sign-in behind a code. A mutation rather than a query on purpose: every lookup counts
 * against the confirm allowance, so nothing may repeat it on its own (refocus, remount, retry).
 */
export function useLookUpDeviceRequest() {
  return useMutation<DeviceLoginRequestInfo, ApiError, string>({
    mutationFn: (userCode) => api<DeviceLoginRequestInfo>('GET', `/api/v1/cli/login/request?user_code=${encodeURIComponent(userCode)}`),
    retry: false,
  })
}

export function useConfirmDevice() {
  return useApiMutation<void, DeviceLoginConfirmRequest>('POST', '/api/v1/cli/login/confirm')
}
