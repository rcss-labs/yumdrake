import type { StepHealthScope } from './queries'

export interface FailingRunsPanelProps {
  scope: StepHealthScope
  use: string
  /** "" for a step that is not run per service. */
  service: string
  onClose: () => void
}

/** The recent runs in which one row of the step health report failed. Contract stub: task T3 implements it. */
export function FailingRunsPanel({ use, service }: FailingRunsPanelProps) {
  return <section aria-label={`Recent failing runs of ${use} ${service}`.trim()} />
}
