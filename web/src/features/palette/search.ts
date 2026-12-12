import { MAX_RESULTS, type PaletteItem } from './types'

/** "42", "#42" or "# 42" is a run number; anything else is not. Contract stub: Task 1. */
export function runNumberFrom(query: string): number | null {
  void query
  return null
}

/** The entries that match the query, best first, with recent entries ahead. Contract stub: Task 1. */
export function searchItems(items: PaletteItem[], query: string, recentIds: string[], limit: number = MAX_RESULTS): PaletteItem[] {
  void query
  void recentIds
  return items.slice(0, limit)
}
