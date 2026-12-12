import type { PaletteGroupChoice, PaletteUnresolved } from '../../api/types'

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
