import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import { useApiGet, useApiMutation } from '../../api/hooks'
import type { ChangeWindow, ChangeWindowList, ChangeWindowRequest } from '../../api/types'

export const changeWindowsKey = ['change-windows']

/** Every window, for anyone signed in; the section lists them and the run screens read their state. */
export function useChangeWindows() {
  return useApiGet<ChangeWindowList>(changeWindowsKey, '/api/v1/change-windows')
}

export function useCreateChangeWindow() {
  return useApiMutation<ChangeWindow, ChangeWindowRequest>('POST', '/api/v1/admin/change-windows', { invalidate: [changeWindowsKey] })
}

export function useUpdateChangeWindow() {
  const queryClient = useQueryClient()
  return useMutation<ChangeWindow, ApiError, { id: number; request: ChangeWindowRequest }>({
    mutationFn: ({ id, request }) => api<ChangeWindow>('PUT', `/api/v1/admin/change-windows/${id}`, request),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: changeWindowsKey }),
  })
}

/** Deletes one window; the id is in the address, so no body is sent. */
export function useDeleteChangeWindow() {
  const queryClient = useQueryClient()
  return useMutation<void, ApiError, number>({
    mutationFn: (id) => api<void>('DELETE', `/api/v1/admin/change-windows/${id}`),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: changeWindowsKey }),
  })
}
