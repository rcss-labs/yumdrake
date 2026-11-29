import { useApiMutation } from '../../api/hooks'
import type { ChangePasswordRequest } from '../../api/types'

/** The body holds both passwords: the caller resets the mutation once it has settled, and nothing is kept in the cache. */
export function useChangePassword() {
  return useApiMutation<void, ChangePasswordRequest>('POST', '/api/v1/me/password', { gcTime: 0 })
}
