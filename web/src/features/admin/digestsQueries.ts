import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import { useApiGet } from '../../api/hooks'
import type { TeamDigest, TeamDigestInput, TeamDigests } from '../../api/types'

export const digestsKey = ['admin', 'digests'] as const

/** The channel without its "#", as the API's path wants it. */
export function channelPath(channel: string): string {
  return `/api/v1/admin/digests/${encodeURIComponent(channel.replace(/^#/, ''))}`
}

/** GET /api/v1/admin/digests (manage_connections). */
export function useTeamDigests() {
  return useApiGet<TeamDigests>(digestsKey, '/api/v1/admin/digests')
}

/** PUT /api/v1/admin/digests/{name}: sets a team's digest and answers the team. The channel goes in the path only. */
export function useSaveTeamDigest() {
  const queryClient = useQueryClient()
  return useMutation<TeamDigest, ApiError, TeamDigestInput & { channel: string }>({
    mutationFn: ({ channel, ...input }) => api<TeamDigest>('PUT', channelPath(channel), input),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: digestsKey }),
  })
}

/** DELETE /api/v1/admin/digests/{name}: the team gets no digest. */
export function useDeleteTeamDigest() {
  const queryClient = useQueryClient()
  return useMutation<void, ApiError, { channel: string }>({
    mutationFn: ({ channel }) => api<void>('DELETE', channelPath(channel)),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: digestsKey }),
  })
}
