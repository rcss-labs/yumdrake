import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import { useApiGet } from '../../api/hooks'

/** The Snyk regions the API offers, with the host each one talks to. */
export const snykRegions = [
  { value: 'us', label: 'US (api.snyk.io)' },
  { value: 'eu', label: 'EU (api.eu.snyk.io)' },
  { value: 'au', label: 'AU (api.au.snyk.io)' },
] as const

/** GET /api/v1/admin/snyk-connection: there is at most one. The token is never sent back, only its last characters. */
export type SnykConnection =
  | { configured: false }
  | {
      configured: true
      region: string
      org_id: string
      token_hint: string
      version: number
      created_at: string
      updated_at: string
    }

/** PUT /api/v1/admin/snyk-connection. Version 0 creates and needs the token; an empty token keeps the stored one. */
export interface SaveSnykConnectionRequest {
  version: number
  region: string
  org_id: string
  token: string
}

/** POST /api/v1/admin/snyk-connection/test: org_name is set when ok is true. */
export interface SnykTestResult {
  ok: boolean
  error_code: string
  message: string
  org_name: string
}

const snykKey = ['admin', 'snyk-connection']
const path = '/api/v1/admin/snyk-connection'

export function useSnykConnection() {
  return useApiGet<SnykConnection>(snykKey, path)
}

/** Creates or changes the connection. The request carries the token, so the mutation is not kept in the cache. */
export function useSaveSnykConnection() {
  const queryClient = useQueryClient()
  return useMutation<SnykConnection, ApiError, SaveSnykConnectionRequest>({
    mutationFn: (request) => api<SnykConnection>('PUT', path, request),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: snykKey }),
    // A stale answer means the page holds an old version: read it again so the next save sends the current one.
    onError: (error) => (error.status === 409 ? queryClient.invalidateQueries({ queryKey: snykKey }) : undefined),
    gcTime: 0,
  })
}

/** Removes the connection; the version goes in the query string so a stale page cannot remove a changed one. */
export function useDeleteSnykConnection() {
  const queryClient = useQueryClient()
  return useMutation<void, ApiError, number>({
    mutationFn: (version) => api<void>('DELETE', `${path}?version=${version}`),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: snykKey }),
    onError: (error) => (error.status === 409 ? queryClient.invalidateQueries({ queryKey: snykKey }) : undefined),
  })
}

/** Tests the stored token; the answer is shown beside the button, so nothing is cached. */
export function useTestSnykConnection() {
  return useMutation<SnykTestResult, ApiError, void>({
    mutationFn: () => api<SnykTestResult>('POST', `${path}/test`),
  })
}
