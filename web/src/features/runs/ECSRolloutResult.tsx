import type { ECSRollout } from '../../api/types'
import { Facts, Note, type Fact } from '../../ui'

const strategyLabels: Record<string, string> = {
  BLUE_GREEN: 'blue/green',
  LINEAR: 'linear',
  CANARY: 'canary',
  ROLLING: 'rolling',
  '': 'rolling',
}

// What ECS reported for a leg's rollout: the strategy, the deployment's stage, the circuit breaker and alarm verdicts,
// any rollback, and the lifecycle hooks. Each row shows only when ECS reported its data.
export function ECSRolloutResult({ rollout }: { rollout: ECSRollout }) {
  const facts: Fact[] = [{ label: 'Strategy', value: strategyOf(rollout) }]
  if (rollout.status !== undefined) facts.push({ label: 'ECS deployment', value: deploymentOf(rollout) })
  if (rollout.circuit_breaker) {
    const { status, failures, threshold } = rollout.circuit_breaker
    facts.push({ label: 'Circuit breaker', value: `${status}: ${failures} of ${threshold} failed tasks` })
  }
  if (rollout.alarms) {
    const triggered = rollout.alarms.triggered ?? []
    facts.push({ label: 'Alarms', value: triggered.length > 0 ? `${rollout.alarms.status} (${triggered.join(', ')})` : rollout.alarms.status })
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
      <Facts items={facts} />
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
                <td>{hook.status}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {hooks.some((hook) => hook.status === 'AWAITING_ACTION') && (
        <Note>A pause hook is waiting: continue or roll back the deployment in ECS.</Note>
      )}
    </div>
  )
}

function strategyOf(rollout: ECSRollout): string {
  const label = strategyLabels[rollout.strategy] ?? rollout.strategy.toLowerCase()
  const rolling = rollout.strategy === '' || rollout.strategy === 'ROLLING'
  return rolling || rollout.bake_time_minutes === undefined ? label : `${label}, bake time ${rollout.bake_time_minutes} min`
}

function deploymentOf(rollout: ECSRollout): string {
  let text = rollout.status ?? ''
  if (rollout.stage) text += ` · stage ${rollout.stage}`
  if (rollout.status_reason) text += ` — ${rollout.status_reason}`
  return text
}
