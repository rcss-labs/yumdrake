import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import { useApiGet, useApiMutation } from '../../api/hooks'
import type { CreateSecretRequest, SecretRef, SecretsResponse, UpdateSecretRequest } from '../../api/types'

export const secretsKey = ['admin', 'secrets']

export function useSecrets() {
  return useApiGet<SecretsResponse>(secretsKey, '/api/v1/admin/secrets')
}

export function useCreateSecret() {
  return useApiMutation<SecretRef, CreateSecretRequest>('POST', '/api/v1/admin/secrets', { invalidate: [secretsKey] })
}

/** Changes the label and the ARN; the id is only in the path and the name cannot change. */
export function useUpdateSecret() {
  const queryClient = useQueryClient()
  return useMutation<SecretRef, ApiError, { id: number; request: UpdateSecretRequest }>({
    mutationFn: ({ id, request }) => api<SecretRef>('PATCH', `/api/v1/admin/secrets/${id}`, request),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: secretsKey }),
  })
}

export function useDeleteSecret() {
  const queryClient = useQueryClient()
  return useMutation<void, ApiError, number>({
    mutationFn: (id) => api<void>('DELETE', `/api/v1/admin/secrets/${id}`),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: secretsKey }),
  })
}
