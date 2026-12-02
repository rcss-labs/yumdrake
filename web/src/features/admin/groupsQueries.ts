import { useMutation, useQueryClient } from '@tanstack/react-query'
import { refreshMe } from '../../auth/sessionCache'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import { useApiGet } from '../../api/hooks'
import type {
  AdminGroup,
  AdminGrant,
  CreateGrantRequest,
  CreateGroupRequest,
  FoldersResponse,
  GrantsResponse,
  GroupsResponse,
  IdpMapping,
  IdpMappingsResponse,
  Inventory,
  PutIdpMappingRequest,
  UpdateGroupRequest,
} from '../../api/types'

const groupsKey = ['admin', 'groups']
const grantsKey = ['admin', 'grants']
const mappingsKey = ['admin', 'idp-mappings']

export const useGroups = () => useApiGet<GroupsResponse>(groupsKey, '/api/v1/admin/groups')
export const useGrants = () => useApiGet<GrantsResponse>(grantsKey, '/api/v1/admin/grants')
export const useMappings = () => useApiGet<IdpMappingsResponse>(mappingsKey, '/api/v1/admin/idp-mappings')
// Only used to fill selects and name folders; the section still works when they fail.
export const useFolderChoices = () => useApiGet<FoldersResponse>(['folders'], '/api/v1/folders')
export const useInventoryChoices = () => useApiGet<Inventory>(['inventory'], '/api/v1/inventory')

// Several of these send a body that is not the whole argument (the id goes in the path), so each calls api() itself.
export function useCreateGroup() {
  const queryClient = useQueryClient()
  return useMutation<AdminGroup, ApiError, CreateGroupRequest>({
    mutationFn: (body) => api<AdminGroup>('POST', '/api/v1/admin/groups', body),
    onSuccess: () => Promise.all([queryClient.invalidateQueries({ queryKey: groupsKey }), refreshMe(queryClient)]),
  })
}

export function useSetGroupAdmin() {
  const queryClient = useQueryClient()
  return useMutation<AdminGroup, ApiError, { id: number } & UpdateGroupRequest>({
    mutationFn: ({ id, admin }) => api<AdminGroup>('PATCH', `/api/v1/admin/groups/${id}`, { admin }),
    onSuccess: () => Promise.all([queryClient.invalidateQueries({ queryKey: groupsKey }), refreshMe(queryClient)]),
  })
}

export interface GrantFailure {
  /** The label or environment name that was being granted, or '' for an unscoped grant. */
  value: string
  error: ApiError
}

export interface AddGrantsResult {
  succeeded: string[]
  failed: GrantFailure[]
}

/**
 * Creates one grant per item, one after another, and never rejects: a failure is reported with its value so the
 * form can keep it selected. The grants list and permissions are refreshed once, after the last request.
 */
export function useAddGrants() {
  const queryClient = useQueryClient()
  return useMutation<AddGrantsResult, never, { value: string; body: CreateGrantRequest }[]>({
    mutationFn: async (items) => {
      const result: AddGrantsResult = { succeeded: [], failed: [] }
      for (const { value, body } of items) {
        try {
          await api<AdminGrant>('POST', '/api/v1/admin/grants', body)
          result.succeeded.push(value)
        } catch (error) {
          result.failed.push({ value, error: error as ApiError })
        }
      }
      return result
    },
    onSettled: () => Promise.all([queryClient.invalidateQueries({ queryKey: grantsKey }), refreshMe(queryClient)]),
  })
}

export interface EditGrantsInput {
  creates: { value: string; body: CreateGrantRequest }[]
  deletes: { value: string; id: number }[]
}

export interface EditGrantsResult {
  created: string[]
  createFailed: GrantFailure[]
  deleted: string[]
  deleteFailed: GrantFailure[]
}

/**
 * Applies an edit of a grant row: every create runs first, then the deletes, so a person never loses access in
 * between. If any create fails nothing is deleted. Never rejects; the grants list and permissions are refreshed
 * once, at the end.
 */
export function useEditGrants() {
  const queryClient = useQueryClient()
  return useMutation<EditGrantsResult, never, EditGrantsInput>({
    mutationFn: async ({ creates, deletes }) => {
      const result: EditGrantsResult = { created: [], createFailed: [], deleted: [], deleteFailed: [] }
      for (const { value, body } of creates) {
        try {
          await api<AdminGrant>('POST', '/api/v1/admin/grants', body)
          result.created.push(value)
        } catch (error) {
          result.createFailed.push({ value, error: error as ApiError })
        }
      }
      if (result.createFailed.length > 0) return result
      for (const { value, id } of deletes) {
        try {
          await api<void>('DELETE', `/api/v1/admin/grants/${id}`)
          result.deleted.push(value)
        } catch (error) {
          result.deleteFailed.push({ value, error: error as ApiError })
        }
      }
      return result
    },
    onSettled: () => Promise.all([queryClient.invalidateQueries({ queryKey: grantsKey }), refreshMe(queryClient)]),
  })
}

export function useRemoveGrant() {
  const queryClient = useQueryClient()
  return useMutation<void, ApiError, number>({
    mutationFn: (id) => api<void>('DELETE', `/api/v1/admin/grants/${id}`),
    onSuccess: () => Promise.all([queryClient.invalidateQueries({ queryKey: grantsKey }), refreshMe(queryClient)]),
  })
}

export function usePutMapping() {
  const queryClient = useQueryClient()
  return useMutation<IdpMapping, ApiError, { idpGroup: string } & PutIdpMappingRequest>({
    mutationFn: ({ idpGroup, group_id }) =>
      api<IdpMapping>('PUT', `/api/v1/admin/idp-mappings/${encodeURIComponent(idpGroup)}`, { group_id }),
    onSuccess: () => Promise.all([queryClient.invalidateQueries({ queryKey: mappingsKey }), refreshMe(queryClient)]),
  })
}

export function useRemoveMapping() {
  const queryClient = useQueryClient()
  return useMutation<void, ApiError, string>({
    mutationFn: (idpGroup) => api<void>('DELETE', `/api/v1/admin/idp-mappings/${encodeURIComponent(idpGroup)}`),
    onSuccess: () => Promise.all([queryClient.invalidateQueries({ queryKey: mappingsKey }), refreshMe(queryClient)]),
  })
}
