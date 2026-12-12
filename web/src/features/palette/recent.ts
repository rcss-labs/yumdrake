import { MAX_RECENT } from './types'

/** The localStorage key of one person's recent palette entries. */
export const recentKey = (userId: number): string => `yumdrake.palette.recent.${userId}`

/** The ids the person chose last, newest first. Storage errors and bad data read as an empty list. */
export function loadRecent(userId: number): string[] {
  try {
    const stored: unknown = JSON.parse(localStorage.getItem(recentKey(userId)) ?? 'null')
    if (!Array.isArray(stored)) return []
    return stored.filter((entry): entry is string => typeof entry === 'string').slice(0, MAX_RECENT)
  } catch {
    return []
  }
}

/** Puts id first in the person's recent list and returns the new list. A failed save still returns the list. */
export function rememberRecent(userId: number, id: string): string[] {
  const next = [id, ...loadRecent(userId).filter((entry) => entry !== id)].slice(0, MAX_RECENT)
  try {
    localStorage.setItem(recentKey(userId), JSON.stringify(next))
  } catch {
    // Storage is blocked or full: the list is still shown for this visit.
  }
  return next
}
