import { Link } from 'react-router-dom'
import type { StepFailingRun, StepRetryOutcome } from '../../api/types'
import { Button, Card, DataTable, ErrorState, Loading, relativeTime } from '../../ui'
import type { DataColumn } from '../../ui'
import { useStepFailingRuns } from './queries'
import type { StepHealthScope } from './queries'
import './failing-runs.css'

export interface FailingRunsPanelProps {
  scope: StepHealthScope
  use: string
  /** "" for a step that is not run per service. */
  service: string
  onClose: () => void
}

/** The text before the run link of each retry outcome. Outcomes without a next run have no link. */
const retryText: Record<StepRetryOutcome, string> = {
  '': 'No re-run yet',
  passed_in_run: 'Passed in the same run',
  passed: 'Passed on re-run ',
  failed_again: 'Failed again in ',
  changed: 'Re-run after a change: ',
}

function RetryCell({ run }: { run: StepFailingRun }) {
  const text = retryText[run.retry]
  if (run.retry_run_id === null) return <>{text}</>
  return (
    <>
      {text}
      <Link to={`/runs/${run.retry_run_id}`}>#{run.retry_run_id}</Link>
    </>
  )
}

const columns: DataColumn<StepFailingRun>[] = [
  { key: 'run', header: 'Run', render: (run) => <Link to={`/runs/${run.run_id}`}>#{run.run_id}</Link> },
  { key: 'job', header: 'Job', render: (run) => run.job },
  { key: 'environment', header: 'Environment', render: (run) => run.environment },
  { key: 'step', header: 'Step', render: (run) => run.step },
  { key: 'when', header: 'When', render: (run) => <span title={run.at}>{relativeTime(run.at)}</span> },
  { key: 'tries', header: 'Tries', render: (run) => run.try },
  {
    key: 'failure',
    header: 'Failure',
    render: (run) => run.failure || (run.state === 'succeeded' ? `Passed on try ${run.try}` : ''),
  },
  { key: 'retry', header: 'Retry', render: (run) => <RetryCell run={run} /> },
]

/** The recent runs in which one row of the step health report failed. */
export function FailingRunsPanel({ scope, use, service, onClose }: FailingRunsPanelProps) {
  const query = useStepFailingRuns(scope, use, service)
  return (
    <section aria-label="Recent failing runs">
      <Card>
        <div className="sh-fr-header">
          <h2>
            Recent failing runs: {use} · {service || 'no service'}
          </h2>
          <Button size="sm" aria-label="Close" onClick={onClose}>
            ×
          </Button>
        </div>
        {query.isPending ? (
          <Loading />
        ) : query.isError ? (
          <ErrorState error={query.error} onRetry={() => void query.refetch()} />
        ) : (
          <DataTable
            label="Recent failing runs"
            columns={columns}
            rows={query.data.runs}
            rowKey={(run) => `${run.run_id}-${run.step}-${run.at}`}
            empty={<p>No failures of this step in the period</p>}
          />
        )}
      </Card>
    </section>
  )
}
