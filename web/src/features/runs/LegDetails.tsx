// What a leg reported beyond its state and time: why it failed, its ECS rollout, its ssm-command result, its Terragrunt, Helm or Kubernetes view and its outputs.
// It sits in a row of its own under the leg, so long values wrap there and the leg itself stays one line.
import { useEffect, useState } from 'react'
import type { RunLeg } from '../../api/types'
import { Facts } from '../../ui'
import { needsAttention } from './consoleModel'
import { rolloutNeedsAttention } from './ecsRollout'
import { ECSRolloutResult } from './ECSRolloutResult'
import { HelmResult } from './HelmResult'
import { K8sResult } from './K8sResult'
import { SSMCommandResult } from './SSMCommandResult'
import { TerragruntResult } from './TerragruntResult'

const outputLabels: Record<string, string> = { image_digest: 'Image', task_definition: 'Task definition' }
const copiedForMs = 2000

const failureOf = (leg: RunLeg): string => (needsAttention(leg.state) ? leg.failure_short : '')

export function hasDetails(leg: RunLeg): boolean {
  return Boolean(
    failureOf(leg) || leg.ecs_rollout || leg.ssm_command || leg.terragrunt || leg.helm || leg.k8s || Object.keys(leg.outputs ?? {}).length > 0,
  )
}

/** Trouble shows its details without being asked, and so does a change that waits for its approval. */
export function opensByItself(leg: RunLeg): boolean {
  return (
    hasDetails(leg) &&
    (needsAttention(leg.state) ||
      (leg.ecs_rollout !== undefined && rolloutNeedsAttention(leg.ecs_rollout)) ||
      leg.terragrunt?.phase === 'awaiting_approval' ||
      leg.helm?.phase === 'awaiting_approval' ||
      leg.k8s?.phase === 'awaiting_approval')
  )
}

export function LegDetails({ leg }: { leg: RunLeg }) {
  const failure = failureOf(leg)
  const outputs = Object.entries(leg.outputs ?? {})
  return (
    <div className="rp-details">
      {failure !== '' && <p className="rp-failure">{failure}</p>}
      {leg.ecs_rollout && <ECSRolloutResult rollout={leg.ecs_rollout} />}
      {leg.ssm_command && <SSMCommandResult result={leg.ssm_command} />}
      {leg.terragrunt && <TerragruntResult view={leg.terragrunt} />}
      {leg.helm && <HelmResult view={leg.helm} />}
      {leg.k8s && <K8sResult view={leg.k8s} />}
      {outputs.length > 0 && (
        <Facts
          className="rp-facts"
          items={outputs.map(([name, value]) => ({
            label: outputLabels[name] ?? name,
            value: <Output label={outputLabels[name] ?? name} value={value} />,
          }))}
        />
      )}
    </div>
  )
}

function Output({ label, value }: { label: string; value: string }) {
  const [copied, setCopied] = useState(false)
  useEffect(() => {
    if (!copied) return
    const timer = setTimeout(() => setCopied(false), copiedForMs)
    return () => clearTimeout(timer)
  }, [copied])
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(value)
      setCopied(true)
    } catch {
      // Copying can be refused (no permission, an insecure page); the text stays selectable.
    }
  }
  return (
    <span className="rp-output">
      <code>{value}</code>
      <button type="button" aria-label={`Copy ${label}`} onClick={() => void copy()}>
        {copied ? 'Copied' : 'Copy'}
      </button>
    </span>
  )
}
