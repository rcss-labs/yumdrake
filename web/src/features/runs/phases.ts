// The blocks of a job that run after its ordinary steps, as people read them on the plan, the run page and the
// job's Definition tab.
import type { StepPhase } from '../../api/types'

/** The block a step belongs to; steps stored before there were phases only know on_failure. */
export function phaseOf(step: { phase?: StepPhase; on_failure?: boolean }): StepPhase {
  return step.phase ?? (step.on_failure ? 'on_failure' : 'run')
}

/** The three blocks after the run, in the order they run: the outcome's own, then always. */
export const afterPhases = ['on_failure', 'on_success', 'always'] as const

export type AfterPhase = (typeof afterPhases)[number]

/** The heading of a block's steps. */
export const phaseTitle: Record<AfterPhase, string> = {
  on_failure: 'If the run fails',
  on_success: 'When the run succeeds',
  always: 'In every case',
}

/** The short mark next to a step of the block on the run page. */
export const phaseMark: Record<AfterPhase, string> = {
  on_failure: 'if the run fails',
  on_success: 'when the run succeeds',
  always: 'in every case',
}
