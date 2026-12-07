import type { SSMCommandResult as SSMCommandResultData } from '../../api/types'
import { Note } from '../../ui'

// One row per instance the command reached. An instance without an exit code (it never reported one) shows a blank cell.
export function SSMCommandResult({ result }: { result: SSMCommandResultData }) {
  const notStarted = result.not_started ?? 0
  return (
    <div className="ui-table-scroll">
      <table className="ui-table">
        <caption>{`Command ${result.command_id}`}</caption>
        <thead>
          <tr>
            <th scope="col">Instance</th>
            <th scope="col">Name</th>
            <th scope="col">Status</th>
            <th scope="col">Exit code</th>
          </tr>
        </thead>
        <tbody>
          {result.instances.map((instance) => (
            <tr key={instance.id}>
              <td>{instance.id}</td>
              <td>{instance.name ?? ''}</td>
              <td>{instance.status}</td>
              <td>{instance.exit_code === undefined ? '' : String(instance.exit_code)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {notStarted > 0 && <Note>{`${notStarted} ${notStarted === 1 ? 'instance' : 'instances'} not started`}</Note>}
    </div>
  )
}
