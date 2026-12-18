import type { K8sObject, K8sView } from '../../api/types'
import { Note } from '../../ui'

const phaseWords: Record<string, string> = {
  inspecting: 'Inspecting',
  no_changes: 'No changes',
  diffed: 'Diffed',
  awaiting_approval: 'Waiting for approval',
  rejected: 'Rejected',
  expired: 'The approval expired',
  changing: 'Changing the cluster',
  waiting: 'Waiting for the workloads',
  cleaning_up: 'Cleaning up',
  done: 'Done',
  failed: 'Failed',
  cancelled: 'Cancelled',
}

/** The numbers and words an object has, in a fixed order; what the task did not read is left out. */
function detailsOf(object: K8sObject): string {
  const parts: string[] = []
  if (object.replicas !== undefined) parts.push(`replicas ${object.replicas}`)
  if (object.previous !== undefined) parts.push(`previous ${object.previous}`)
  if (object.ready !== undefined) parts.push(`ready ${object.ready}`)
  if (object.min !== undefined) parts.push(`min ${object.min}`)
  if (object.max !== undefined) parts.push(`max ${object.max}`)
  if (object.suspend !== undefined) parts.push(`suspend ${object.suspend}`)
  if (object.status) parts.push(`status ${object.status}`)
  return parts.join(', ')
}

/** What a k8s-* leg shows: where it works, what it touches, by kind and name. Never a manifest, a diff or a value. */
export function K8sResult({ view }: { view: K8sView }) {
  const approvers = view.approved_by ?? []
  const objects = view.objects ?? []
  const hasCounts = view.use === 'k8s-apply' && (view.add !== undefined || view.change !== undefined || view.remove !== undefined)
  const jobWords = view.job
    ? `Job ${view.job}${view.status ? `, status ${view.status}` : ''}${view.exit_code !== undefined && view.exit_code !== null ? `, exit code ${view.exit_code}` : ''}`
    : ''
  return (
    <div className="rp-k8s">
      <p>{phaseWords[view.phase] ?? view.phase}</p>
      <p>{`Namespace ${view.namespace} on cluster ${view.cluster}`}</p>
      {view.target && <p>{`Target ${view.target}`}</p>}
      {jobWords && <p>{jobWords}</p>}
      {view.commit && <p>{`Commit ${view.commit.slice(0, 12)}`}</p>}
      {approvers.length > 0 && <p>{`Approved by ${approvers.join(', ')}`}</p>}
      {hasCounts && <p>{`${view.add ?? 0} to add, ${view.change ?? 0} to change, ${view.remove ?? 0} to remove`}</p>}
      {objects.length > 0 && (
        <div className="ui-table-scroll">
          <table className="ui-table">
            <caption>Objects</caption>
            <thead>
              <tr>
                <th scope="col">Change</th>
                <th scope="col">Kind</th>
                <th scope="col">Name</th>
                <th scope="col">Details</th>
              </tr>
            </thead>
            <tbody>
              {objects.map((object) => (
                <tr key={`${object.kind}/${object.namespace ?? ''}/${object.name}`}>
                  <td>{object.change ?? ''}</td>
                  <td>{object.kind}</td>
                  <td>{object.name}</td>
                  <td>{detailsOf(object)}</td>
                </tr>
              ))}
            </tbody>
          </table>
          {view.truncated && <Note>and more, not listed (the counts above are exact)</Note>}
        </div>
      )}
      <Note>Manifests, diffs, and Secret and ConfigMap data are never shown.</Note>
    </div>
  )
}
