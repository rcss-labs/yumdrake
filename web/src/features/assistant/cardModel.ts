// What an assistant card is about: the permission it needs, its title, and whether its action still applies to a run.
import type { Action, AssistantCard, RunState } from '../../api/types'

export const CARD_HEADER = 'X-Yumdrake-Assistant-Card'

export function cardAction(kind: AssistantCard['kind']): Action {
  return kind === 'cancel' ? 'cancel' : 'run'
}

export function cardTitle(card: AssistantCard, jobName?: string): string {
  switch (card.kind) {
    case 'rerun_failed':
      return `Re-run the failed services of run #${card.run_id}`
    case 'cancel':
      return `Cancel run #${card.run_id}`
    case 'run':
      return `Run ${jobName || `#${card.job_id}`} in ${cardEnvironment(card)}`
  }
}

export function cardEnvironment(card: AssistantCard): string {
  const environment = card.params.environment
  return typeof environment === 'string' ? environment : ''
}

// The same states the run page's buttons use (RunActions.tsx).
const rerunnable: RunState[] = ['partially_succeeded', 'failed', 'cancelled']
const cancellable: RunState[] = ['planned', 'waiting_approval', 'queued', 'running']

export const rerunApplies = (state: RunState): boolean => rerunnable.includes(state)
export const cancelApplies = (state: RunState): boolean => cancellable.includes(state)
