import type { PaletteItem, PaletteSources } from './types'

/** The entry that opens run number n; the run page itself answers 404 or "no access". */
export function runItem(n: number): PaletteItem {
  return { id: `run:${n}`, kind: 'run', title: `Run #${n}`, target: { kind: 'navigate', to: `/runs/${n}` } }
}

/**
 * Every entry the person may use, in this order: pages, jobs, services, environments, actions.
 * Contract stub: implemented in Task 3 of docs/superpowers/plans/2026-12-12-palette.md.
 */
export function buildItems(sources: PaletteSources): PaletteItem[] {
  void sources
  return []
}
