import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import { useApiGet, useApiMutation } from '../../api/hooks'

/** One TerraDuckTel connection as the API shows it. The key itself is never sent back: only its last four characters. */
export interface TerraDuckTelConnection {
  id: number
  name: string
  url: string
  key_hint: string
  allowed_labels: string[]
  plan_timeout_seconds: number
  approval_timeout_seconds: number
  apply_timeout_seconds: number
  version: number
  created_at: string
  updated_at: string
}

export interface TerraDuckTelConnectionsResponse {
  connections: TerraDuckTelConnection[]
}

/** POST /api/v1/admin/terraducktel-connections. Timeouts in seconds; 0 means the server default. */
export interface CreateTerraDuckTelConnectionRequest {
  name: string
  url: string
  key: string
  allowed_labels: string[]
  plan_timeout_seconds: number
  approval_timeout_seconds: number
  apply_timeout_seconds: number
}

/** PUT /api/v1/admin/terraducktel-connections/{id}. An empty key keeps the stored one. The name cannot change. */
export interface UpdateTerraDuckTelConnectionRequest {
  version: number
  url: string
  key: string
  allowed_labels: string[]
  plan_timeout_seconds: number
  approval_timeout_seconds: number
  apply_timeout_seconds: number
}

/** POST /api/v1/admin/terraducktel-connections/{id}/test. `version` and `workspaces` are set when `ok` is true. */
export interface TerraDuckTelTestResult {
  ok: boolean
  error_code: string
  message: string
  version: string
  workspaces: number
}

const terraDuckTelKey = ['admin', 'terraducktel-connections']
const collectionPath = '/api/v1/admin/terraducktel-connections'

export function useTerraDuckTelConnections() {
  return useApiGet<TerraDuckTelConnectionsResponse>(terraDuckTelKey, collectionPath)
}

/** Creates a connection. The request carries the key, so the mutation is not kept in the cache. */
export function useCreateTerraDuckTelConnection() {
  return useApiMutation<TerraDuckTelConnection, CreateTerraDuckTelConnectionRequest>('POST', collectionPath, {
    invalidate: [terraDuckTelKey],
    gcTime: 0,
  })
}

/** Edits one connection. The request may carry the key, so the mutation is not kept in the cache. */
export function useUpdateTerraDuckTelConnection() {
  const queryClient = useQueryClient()
  return useMutation<TerraDuckTelConnection, ApiError, { id: number; request: UpdateTerraDuckTelConnectionRequest }>({
    mutationFn: ({ id, request }) => api<TerraDuckTelConnection>('PUT', `${collectionPath}/${id}`, request),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: terraDuckTelKey }),
    // A stale answer means the list holds an old version: read it again so the next Edit sends the current one.
    onError: (error) => (error.status === 409 ? queryClient.invalidateQueries({ queryKey: terraDuckTelKey }) : undefined),
    gcTime: 0,
  })
}

/** Deletes one connection; the version is sent in the query string so a stale list cannot delete a changed row. */
export function useDeleteTerraDuckTelConnection() {
  const queryClient = useQueryClient()
  return useMutation<void, ApiError, { id: number; version: number }>({
    mutationFn: ({ id, version }) => api<void>('DELETE', `${collectionPath}/${id}?version=${version}`),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: terraDuckTelKey }),
    onError: (error) => (error.status === 409 ? queryClient.invalidateQueries({ queryKey: terraDuckTelKey }) : undefined),
  })
}

/** Tests one connection; the answer is shown in its row, so nothing is cached. */
export function useTestTerraDuckTelConnection() {
  return useMutation<TerraDuckTelTestResult, ApiError, number>({
    mutationFn: (id) => api<TerraDuckTelTestResult>('POST', `${collectionPath}/${id}/test`),
  })
}
