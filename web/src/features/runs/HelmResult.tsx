import type { HelmView } from '../../api/types'
import { Note } from '../../ui'

const phaseWords: Record<string, string> = {
  inspecting: 'Inspecting',
  diffed: 'Diffed',
  no_changes: 'No changes',
  not_installed: 'Not installed',
  awaiting_approval: 'Waiting for approval',
  rejected: 'Rejected',
  expired: 'The approval expired',
  changing: 'Changing the release',
  done: 'Done',
  failed: 'Failed',
  cancelled: 'Cancelled',
}

/** What a helm-* leg shows: the release and what the change does, by kind, namespace and name. Never a value or a manifest. */
export function HelmResult({ view }: { view: HelmView }) {
  const approvers = view.approved_by ?? []
  const summary = view.summary
  const resources = summary?.resources ?? []
  return (
    <div className="rp-helm">
      <p>{phaseWords[view.phase] ?? view.phase}</p>
      <p>{`Release ${view.release} in namespace ${view.namespace} on cluster ${view.cluster}`}</p>
      {view.chart && <p>{`Chart ${view.chart}${view.version ? `, version ${view.version}` : ''}`}</p>}
      {view.commit && <p>{`Commit ${view.commit.slice(0, 12)}`}</p>}
      {approvers.length > 0 && <p>{`Approved by ${approvers.join(', ')}`}</p>}
      {view.from_revision ? <p>{`Was at revision ${view.from_revision}`}</p> : null}
      {view.revision ? <p>{`Now at revision ${view.revision}`}</p> : null}
      {summary && <p>{`${summary.add} to add, ${summary.change} to change, ${summary.remove} to remove`}</p>}
      {resources.length > 0 && (
        <div className="ui-table-scroll">
          <table className="ui-table">
            <caption>Resources</caption>
            <thead>
              <tr>
                <th scope="col">Change</th>
                <th scope="col">Kind</th>
                <th scope="col">Namespace</th>
                <th scope="col">Name</th>
              </tr>
            </thead>
            <tbody>
              {resources.map((resource) => (
                <tr key={`${resource.api ?? ''}/${resource.kind}/${resource.namespace ?? ''}/${resource.name}`}>
                  <td>{resource.change}</td>
                  <td>{resource.kind}</td>
                  <td>{resource.namespace ?? ''}</td>
                  <td>{resource.name}</td>
                </tr>
              ))}
            </tbody>
          </table>
          {summary?.truncated && <Note>and more, not listed (the counts above are exact)</Note>}
        </div>
      )}
      <Note>Values and rendered manifests are never shown.</Note>
    </div>
  )
}
