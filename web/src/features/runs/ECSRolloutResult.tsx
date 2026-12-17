import type { ECSRollout } from '../../api/types'
import { Facts, Note, type Fact } from '../../ui'
import { awaitsAction, plainStatus, stageText } from './ecsRollout'

const strategyLabels: Record<string, string> = {
  BLUE_GREEN: 'blue/green',
  LINEAR: 'linear',
  CANARY: 'canary',
  ROLLING: 'rolling',
  '': 'rolling',
}

// What ECS reported for a leg's rollout: the deployment and its strategy, the stage, the circuit breaker and alarm
// verdicts, any rollback, and the lifecycle hooks. Each row shows only when ECS reported its data, and a circuit breaker
// or alarms the service does not use are left out.
export function ECSRolloutResult({ rollout }: { rollout: ECSRollout }) {
  const facts: Fact[] = [{ label: 'Deployment', value: rollout.status ? `${plainStatus(rollout.status)}, ${strategyOf(rollout)}` : strategyOf(rollout) }]
  if (rollout.stage) facts.push({ label: 'Stage', value: stageText(rollout.stage) })
  if (rollout.status_reason) facts.push({ label: 'Reason', value: rollout.status_reason })
  if (rollout.circuit_breaker && rollout.circuit_breaker.status !== 'DISABLED') {
    const { status, failures, threshold } = rollout.circuit_breaker
    facts.push({ label: 'Circuit breaker', value: `${plainStatus(status)}: ${failures} of ${threshold} failed tasks` })
  }
  if (rollout.alarms && rollout.alarms.status !== 'DISABLED') {
    const status = plainStatus(rollout.alarms.status)
    const triggered = rollout.alarms.triggered ?? []
    facts.push({ label: 'Alarms', value: triggered.length > 0 ? `${status} (${triggered.join(', ')})` : status })
  }
  if (rollout.rollback) facts.push({ label: 'Rollback', value: rollout.rollback.reason })
  if (rollout.via === 'ecs-rollback') {
    const value =
      rollout.status === 'ROLLBACK_SUCCESSFUL'
        ? 'ECS rolled back the deployment in progress'
        : 'ECS is rolling back the deployment in progress'
    facts.push({ label: 'Restore', value })
  }

  const hooks = rollout.hooks ?? []
  const hooksCaption = rollout.service_deployment
    ? `Lifecycle hooks of ${rollout.service_deployment.split('/').pop()}`
    : 'Lifecycle hooks'
  return (
    <div className="ui-table-scroll">
      {awaitsAction(rollout) && <Note tone="warning">A pause hook is waiting: continue or roll back the deployment in ECS.</Note>}
      <Facts className="rp-facts" items={facts} />
      {hooks.length > 0 && (
        <table className="ui-table">
          <caption>{hooksCaption}</caption>
          <thead>
            <tr>
              <th scope="col">Hook</th>
              <th scope="col">Target</th>
              <th scope="col">Status</th>
            </tr>
          </thead>
          <tbody>
            {hooks.map((hook) => (
              <tr key={hook.id}>
                <td>{hook.id}</td>
                <td>{hook.target ?? hook.target_type ?? ''}</td>
                <td>{plainStatus(hook.status)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  )
}

function strategyOf(rollout: ECSRollout): string {
  const label = strategyLabels[rollout.strategy] ?? rollout.strategy.toLowerCase()
  const rolling = rollout.strategy === '' || rollout.strategy === 'ROLLING'
  return rolling || rollout.bake_time_minutes === undefined ? label : `${label}, bake time ${rollout.bake_time_minutes} min`
}
