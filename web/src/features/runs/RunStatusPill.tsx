import { StatusPill } from '../../ui'
import type { RunSummary } from '../../api/types'
import { withWarnings } from './runModel'

/** The status of a run, with "with warnings" beside it when it succeeded although a step allowed to fail did. */
export function RunStatusPill({ run }: { run: Pick<RunSummary, 'state' | 'summary'> }) {
  return (
    <>
      <StatusPill status={run.state} />
      {withWarnings(run) && (
        <span className="runs-warnings" title="A step that is allowed to fail did fail; the run went on.">
          {' '}
          with warnings
        </span>
      )}
    </>
  )
}
