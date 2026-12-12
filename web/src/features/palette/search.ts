import { runItem } from './items'
import { MAX_RESULTS, type PaletteItem } from './types'

const RUN_NUMBER_QUERY = /^#?\s*(\d{1,9})$/
const RUN_ID = /^run:([1-9]\d*)$/
const RECENT_BONUS = 10

/** "42", "#42" or "# 42" is a run number; anything else is not. */
export function runNumberFrom(query: string): number | null {
  const match = RUN_NUMBER_QUERY.exec(query.trim())
  if (!match) return null
  const n = Number(match[1])
  return n > 0 ? n : null
}

/** The entries that match the query, best first, with recent entries ahead. */
export function searchItems(items: PaletteItem[], query: string, recentIds: string[], limit: number = MAX_RESULTS): PaletteItem[] {
  const recent = recentEntries(items, recentIds)
  const recentSet = new Set(recent.map((item) => item.id))
  const candidates = [...recent, ...items.filter((item) => !recentSet.has(item.id))]
  const runNumber = runNumberFrom(query)
  const q = query.trim().toLowerCase()

  if (q === '') return candidates.slice(0, limit)

  const tokens = q.split(/\s+/)
  const scored: { item: PaletteItem; score: number }[] = []
  for (const item of candidates) {
    const haystack = [item.title, item.subtitle, ...(item.keywords ?? [])].join(' ').toLowerCase()
    if (!tokens.every((token) => haystack.includes(token))) continue
    const bonus = recentSet.has(item.id) ? RECENT_BONUS : 0
    scored.push({ item, score: titleScore(item.title, q, tokens[0] ?? '') + bonus })
  }
  scored.sort((a, b) => b.score - a.score)
  return withRunFirst(scored.map((entry) => entry.item), runNumber, limit)
}

/** Recent ids in order, each resolved to its item, or rebuilt for a run; ids that resolve to nothing are skipped. */
function recentEntries(items: PaletteItem[], recentIds: string[]): PaletteItem[] {
  const byId = new Map(items.map((item) => [item.id, item]))
  const seen = new Set<string>()
  const result: PaletteItem[] = []
  for (const id of recentIds) {
    if (seen.has(id)) continue
    const run = RUN_ID.exec(id)
    const item = byId.get(id) ?? (run ? runItem(Number(run[1])) : undefined)
    if (!item) continue
    seen.add(id)
    result.push(item)
  }
  return result
}

/** 3 for a title that starts with the query, 2 for a title word that starts with the first token, else 1. */
function titleScore(title: string, query: string, firstToken: string): number {
  const lower = title.toLowerCase()
  if (lower.startsWith(query)) return 3
  return lower.split(/[\s_/-]+/).some((word) => word.startsWith(firstToken)) ? 2 : 1
}

/** Puts the run named by the query first, replacing any other entry with the same id, then cuts to the limit. */
function withRunFirst(ranked: PaletteItem[], runNumber: number | null, limit: number): PaletteItem[] {
  if (runNumber === null) return ranked.slice(0, limit)
  const runId = `run:${runNumber}`
  return [runItem(runNumber), ...ranked.filter((item) => item.id !== runId)].slice(0, limit)
}
