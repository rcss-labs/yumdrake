import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import { useApiGet, useApiMutation } from '../../api/hooks'
import type { HelmRepository, HelmRepositoriesResponse } from '../../api/types'

/** POST /api/v1/admin/helm-repositories. The request carries the password, so the mutation is not kept in the cache. */
export interface CreateHelmRepositoryRequest {
  name: string
  url: string
  username: string
  password: string
}

/** PUT /api/v1/admin/helm-repositories/{id}. A missing password keeps the stored one. The name cannot change. */
export interface UpdateHelmRepositoryRequest {
  version: number
  url: string
  username: string
  password?: string
}

const helmRepositoriesKey = ['admin', 'helm-repositories']
const collectionPath = '/api/v1/admin/helm-repositories'

export function useHelmRepositories() {
  return useApiGet<HelmRepositoriesResponse>(helmRepositoriesKey, collectionPath)
}

export function useCreateHelmRepository() {
  return useApiMutation<HelmRepository, CreateHelmRepositoryRequest>('POST', collectionPath, {
    invalidate: [helmRepositoriesKey],
    gcTime: 0,
  })
}

/** Edits one repository. The request may carry the password, so the mutation is not kept in the cache. */
export function useUpdateHelmRepository() {
  const queryClient = useQueryClient()
  return useMutation<HelmRepository, ApiError, { id: number; request: UpdateHelmRepositoryRequest }>({
    mutationFn: ({ id, request }) => api<HelmRepository>('PUT', `${collectionPath}/${id}`, request),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: helmRepositoriesKey }),
    // A stale answer means the list holds an old version: read it again so the next Edit sends the current one.
    onError: (error) => (error.status === 409 ? queryClient.invalidateQueries({ queryKey: helmRepositoriesKey }) : undefined),
    gcTime: 0,
  })
}

export function useDeleteHelmRepository() {
  const queryClient = useQueryClient()
  return useMutation<void, ApiError, number>({
    mutationFn: (id) => api<void>('DELETE', `${collectionPath}/${id}`),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: helmRepositoriesKey }),
  })
}
