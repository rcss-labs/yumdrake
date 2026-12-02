import { useMutation } from '@tanstack/react-query'
import { useQueryClient } from '@tanstack/react-query'
import { meQueryKey } from '../../auth/sessionCache'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import { useApiGet, useApiMutation } from '../../api/hooks'
import type { AdminUser, CreateUserRequest, GroupsResponse, PasswordResetLink, UpdateUserRequest, UsersResponse } from '../../api/types'

export const usersKey = ['admin', 'users']
export const groupsKey = ['admin', 'groups']

export function useUsers() {
  return useApiGet<UsersResponse>(usersKey, '/api/v1/admin/users')
}

/** Only fetched while the group editor is open. */
export function useGroups(enabled: boolean) {
  return useApiGet<GroupsResponse>(groupsKey, '/api/v1/admin/groups', { enabled })
}

export function useCreateUser() {
  return useApiMutation<AdminUser, CreateUserRequest>('POST', '/api/v1/admin/users', {
    invalidate: [usersKey, groupsKey, meQueryKey],
    // The request body holds the new password: drop the mutation from the cache once nothing observes it.
    gcTime: 0,
  })
}

/**
 * Mints a one-time reset link for a local user (no body). The link is returned to the caller only: nothing is
 * invalidated, and the mutation is dropped from the cache once nothing observes it.
 */
export function useCreatePasswordReset() {
  return useMutation<PasswordResetLink, ApiError, number>({
    mutationFn: (id) => api<PasswordResetLink>('POST', `/api/v1/admin/users/${id}/password-reset`),
    gcTime: 0,
  })
}

/** DELETE one user who has no history; the server answers 409 with its reason otherwise. */
export function useDeleteUser() {
  const queryClient = useQueryClient()
  return useMutation<void, ApiError, number>({
    mutationFn: (id) => api<void>('DELETE', `/api/v1/admin/users/${id}`),
    onSuccess: async () => {
      await Promise.all([usersKey, groupsKey].map((queryKey) => queryClient.invalidateQueries({ queryKey })))
    },
  })
}

export type UserChange = UpdateUserRequest & { id: number }

/** PATCH one user; the id goes into the path and is not sent in the body. */
export function useUpdateUser() {
  const queryClient = useQueryClient()
  return useMutation<AdminUser, ApiError, UserChange>({
    mutationFn: ({ id, ...change }) => api<AdminUser>('PATCH', `/api/v1/admin/users/${id}`, change),
    onSuccess: async () => {
      await Promise.all([usersKey, groupsKey, meQueryKey].map((queryKey) => queryClient.invalidateQueries({ queryKey })))
    },
  })
}
