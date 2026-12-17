// How an ECS rollout reads in plain words, and when it needs someone to look at it.
import type { ECSRollout } from '../../api/types'

const stageWords: Record<string, string> = {
  SCALE_UP: 'scaling up',
  TEST_TRAFFIC_SHIFT: 'shifting test traffic',
  PRODUCTION_TRAFFIC_SHIFT: 'shifting production traffic',
  BAKE_TIME: 'baking',
  CLEAN_UP: 'cleaning up',
}

const statusWords: Record<string, string> = { ROLLBACK_SUCCESSFUL: 'Rolled back', ROLLBACK_IN_PROGRESS: 'Rolling back' }

/** An ECS constant as a phrase: IN_PROGRESS is "In progress". */
export function plainStatus(constant: string): string {
  if (statusWords[constant]) return statusWords[constant]
  const words = constant.toLowerCase().replaceAll('_', ' ')
  return words.charAt(0).toUpperCase() + words.slice(1)
}

export function stageText(stage: string): string {
  return stageWords[stage] ?? stage.toLowerCase().replaceAll('_', ' ')
}

export const awaitsAction = (rollout: ECSRollout): boolean => (rollout.hooks ?? []).some((hook) => hook.status === 'AWAITING_ACTION')

/** ECS went back, or is going back, to the previous revision. A restore that asked ECS to do so is not trouble unless it failed. */
export function rollbackNote(rollout: ECSRollout): string {
  if (rollout.status === 'ROLLBACK_FAILED') return 'rollback failed'
  if (rollout.via === 'ecs-rollback') return ''
  if (rollout.status === 'ROLLBACK_SUCCESSFUL') return 'rolled back'
  if (rollout.rollback || rollout.status?.startsWith('ROLLBACK_')) return 'rolling back'
  return ''
}

export function rolloutNeedsAttention(rollout: ECSRollout): boolean {
  return (
    rollbackNote(rollout) !== '' ||
    awaitsAction(rollout) ||
    rollout.circuit_breaker?.status === 'TRIGGERED' ||
    rollout.alarms?.status === 'TRIGGERED' ||
    (rollout.alarms?.triggered ?? []).length > 0
  )
}
