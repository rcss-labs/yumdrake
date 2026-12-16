import type { JobGroup, PaletteGroupChoice, PaletteUnresolved } from '../../api/types'
import { serviceKey, type Choices } from './runSelection'

/**
 * What the command palette hands the run form, in the router's location state (never in the URL): the values to
 * start from. It fills the form only; the person still checks it and presses Run.
 */
export interface RunPrefill {
  /** The person's words, shown in the banner above the form. */
  text: string
  /** Input values by name, already accepted by the server against the job's input rules. */
  inputs: Record<string, string>
  selection: PaletteGroupChoice[]
  /** What was not filled in, with why. */
  unresolved: PaletteUnresolved[]
}

/** The key of the prefill in location.state: navigate(to, { state: { [RUN_PREFILL_STATE]: prefill } }). */
export const RUN_PREFILL_STATE = 'runPrefill'

const isObject = (value: unknown): value is Record<string, unknown> => typeof value === 'object' && value !== null && !Array.isArray(value)

/** The prefill from a router's location state, or null when there is none or it is malformed. */
export function readRunPrefill(state: unknown): RunPrefill | null {
  if (!isObject(state)) return null
  const prefill = state[RUN_PREFILL_STATE]
  if (!isObject(prefill)) return null
  const { text, inputs, selection, unresolved } = prefill
  if (typeof text !== 'string' || !isObject(inputs) || !Object.values(inputs).every((value) => typeof value === 'string')) return null
  if (!Array.isArray(selection) || !Array.isArray(unresolved)) return null
  return prefill as unknown as RunPrefill
}

/** The form's choices for a prefill: the version of each group it names, and the services it leaves out unticked. */
export function choicesFromPrefill(groups: JobGroup[], prefill: RunPrefill): Choices {
  const choices: Choices = { unticked: {}, versions: {}, overrides: {}, configBranches: {} }
  for (const entry of prefill.selection) {
    const group = groups.find((candidate) => candidate.id === entry.group)
    if (!group) continue
    if (entry.version !== '') choices.versions[group.id] = entry.version
    if (entry.services.length > 0) {
      for (const service of group.services ?? []) {
        if (!entry.services.includes(service)) choices.unticked[serviceKey(group, service)] = true
      }
    }
  }
  return choices
}
