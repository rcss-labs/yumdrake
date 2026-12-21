import type { AssistantStatus, PaletteMatch } from '../../api/types'
import type { RunPrefill } from '../jobs/runPrefill'
import { runNumberFrom } from './search'

/** Why "fill the run form from plain words" is not offered right now, in a few words; null when it is. */
export function fillOffReason(status: AssistantStatus | undefined, assistantVisible: boolean): string | null {
  if (!status) return 'the assistant is still loading'
  if (!status.available) return 'the assistant is not set up'
  if (!status.enabled) return 'the assistant is switched off'
  if (status.features_off.includes('palette_ask')) return 'an admin turned it off'
  if (!status.may_use || !assistantVisible) return 'you have no access to the assistant'
  if (status.month_exhausted) return "the assistant's monthly budget is used up"
  if (status.day_cap > 0 && status.day_used >= status.day_cap) return "you have used today's assistant allowance"
  return null
}

/** Two or more words that are not a run number: worth asking the assistant about. */
export function looksLikeWords(query: string): boolean {
  const trimmed = query.trim()
  if (trimmed === '' || runNumberFrom(trimmed) !== null) return false
  return trimmed.split(/\s+/).length >= 2
}

export function prefillOf(match: PaletteMatch, text: string): RunPrefill {
  return { text, inputs: match.inputs, selection: match.selection, unresolved: match.unresolved }
}

export function runFormPath(match: PaletteMatch): string {
  return `/jobs/${encodeURIComponent(match.job_id)}?tab=run&env=${encodeURIComponent(match.environment)}`
}

/** A short line for one match: environment, versions, inputs and how much was left unfilled. */
export function matchSummary(match: PaletteMatch): string {
  const parts = [match.environment]
  for (const choice of match.selection) parts.push(`${choice.group} ${choice.version}`)
  for (const [name, value] of Object.entries(match.inputs)) parts.push(`${name} ${value}`)
  if (match.unresolved.length > 0) parts.push(`${match.unresolved.length} not filled`)
  return parts.join(' · ')
}
