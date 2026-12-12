/** The localStorage key of one person's recent palette entries. */
export const recentKey = (userId: number): string => `yumdrake.palette.recent.${userId}`

/** The ids the person chose last, newest first. Contract stub: Task 2. */
export function loadRecent(userId: number): string[] {
  void userId
  return []
}

/** Puts id first in the person's recent list and returns the new list. Contract stub: Task 2. */
export function rememberRecent(userId: number, id: string): string[] {
  void userId
  return [id]
}
