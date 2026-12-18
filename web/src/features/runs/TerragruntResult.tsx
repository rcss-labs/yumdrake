import type { TerragruntChange, TerragruntUnit, TerragruntView } from '../../api/types'
import { Note } from '../../ui'

const phaseWords: Record<string, string> = {
  planning: 'Planning',
  planned: 'Planned',
  no_changes: 'No changes',
  destroy_refused: 'Refused: the plan destroys resources and allow_destroy is not set',
  awaiting_approval: 'Waiting for approval',
  rejected: 'Rejected',
  expired: 'The approval expired',
  applying: 'Applying the saved plan',
  applied: 'Applied',
  failed: 'Failed',
  cancelled: 'Cancelled',
}

// A delete with a create is Terraform's replace; a lone delete is a destroy. Both are marked in the table.
function actionsOf(change: TerragruntChange): { text: string; marked: boolean } {
  const deletes = change.actions.includes('delete')
  if (deletes && change.actions.includes('create')) return { text: 'replace', marked: true }
  if (deletes) return { text: 'destroy', marked: true }
  return { text: change.actions.join(', '), marked: false }
}

function UnitTable({ unit }: { unit: TerragruntUnit }) {
  const changes = unit.changes ?? []
  return (
    <div className="ui-table-scroll">
      <p>{`${unit.unit}: ${unit.add} to add, ${unit.change} to change, ${unit.destroy} to destroy`}</p>
      <table className="ui-table">
        <caption>{unit.unit}</caption>
        {changes.length === 0 ? (
          <tbody>
            <tr>
              <td colSpan={2}>No changes</td>
            </tr>
          </tbody>
        ) : (
          <>
            <thead>
              <tr>
                <th scope="col">Address</th>
                <th scope="col">Actions</th>
              </tr>
            </thead>
            <tbody>
              {changes.map((change) => {
                const actions = actionsOf(change)
                return (
                  <tr key={change.address}>
                    <td>{change.address}</td>
                    <td>{actions.marked ? <strong>{actions.text}</strong> : actions.text}</td>
                  </tr>
                )
              })}
            </tbody>
          </>
        )}
      </table>
      {unit.truncated && <Note>and more, not listed (the counts above are exact)</Note>}
    </div>
  )
}

export function TerragruntResult({ view }: { view: TerragruntView }) {
  const approvers = view.approved_by ?? []
  const summary = view.summary
  return (
    <div className="rp-terragrunt">
      <p>{phaseWords[view.phase] ?? view.phase}</p>
      {view.commit && <p>{`Commit ${view.commit.slice(0, 12)}`}</p>}
      {approvers.length > 0 && <p>{`Approved by ${approvers.join(', ')}`}</p>}
      {summary && <p>{`${summary.add} to add, ${summary.change} to change, ${summary.destroy} to destroy`}</p>}
      {summary?.units.map((unit) => <UnitTable key={unit.unit} unit={unit} />)}
      <Note>The full output is in the step's log.</Note>
    </div>
  )
}
