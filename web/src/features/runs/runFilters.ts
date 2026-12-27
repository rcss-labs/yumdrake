import type { ListField, ListOption } from '../../ui'
import { statusRank } from '../../ui'
import type { RunState, RunSummary, RunsFilter, RunsFilterValues, RunsSort } from '../../api/types'
import type { ListView } from '../../ui'

// The status choices; the address holds these values (?status=failed). Failed also holds partly succeeded runs and runs
// that need reconciliation: both need a person to look. "Cancelled or stopped" is everything else that ended without success.
export const statesByStatus: Record<string, RunState[]> = {
  failed: ['failed', 'partially_succeeded', 'needs_reconciliation'],
  succeeded: ['succeeded'],
  running: ['queued', 'running', 'cancelling'],
  waiting: ['planned', 'waiting_approval', 'resolving'],
  stopped: ['cancelled', 'rejected', 'expired', 'invalidated'],
}

export const statusOptions: ListOption[] = [
  { value: 'failed', label: 'Failed' },
  { value: 'succeeded', label: 'Succeeded' },
  { value: 'running', label: 'Running' },
  { value: 'waiting', label: 'Waiting' },
  { value: 'stopped', label: 'Cancelled or stopped' },
]

/** The states of the chosen statuses together; a value that is no status is ignored. */
export const statesOfStatuses = (chosen: string[] | undefined): RunState[] => (chosen ?? []).flatMap((value) => (Object.hasOwn(statesByStatus, value) ? statesByStatus[value]! : []))

export const defaultRunSort = { key: 'started', direction: 'desc' } as const

/**
 * The fields of the run list. The server filters and sorts, so the filters hold `options` and the sorts only say that they exist.
 * A job's own history has no Job filter or sort.
 */
export function runListFields(values: RunsFilterValues | undefined, withJob: boolean): ListField<RunSummary>[] {
  const names = (list: string[] | undefined): ListOption[] => (list ?? []).map((value) => ({ value, label: value }))
  return [
    { key: 'status', label: 'Status', kind: 'status', options: statusOptions, sort: (run) => statusRank(run.state) },
    { key: 'environment', label: 'Environment', options: names(values?.environments), sort: (run) => run.environment },
    { key: 'label', label: 'Label', options: names(values?.labels) },
    ...(withJob
      ? [{ key: 'job', label: 'Job', options: (values?.jobs ?? []).map((job) => ({ value: String(job.id), label: job.name })), sort: (run: RunSummary) => run.job_name } satisfies ListField<RunSummary>]
      : []),
    { key: 'by', label: 'Started by', options: values?.people ?? [], sort: (run) => run.requested_by_name },
    { key: 'started', label: 'Started', kind: 'time', sort: (run) => run.started_at ?? run.created_at },
    { key: 'run', label: 'Run', kind: 'number', sort: (run) => run.id },
    { key: 'duration', label: 'Duration', kind: 'duration', sort: (run) => (run.started_at && run.finished_at ? Date.parse(run.finished_at) - Date.parse(run.started_at) : null) },
  ]
}

const positive = (values: string[] | undefined) => (values ?? []).map(Number).filter((value) => Number.isInteger(value) && value > 0)

/** What the server is asked for a list view: the chosen filters, the search (already waited for) and the order, always with its direction. */
export function runsFilterOf(view: ListView, query: string, job?: number): RunsFilter {
  const states = statesOfStatuses(view.filters.status)
  const environments = view.filters.environment ?? []
  const labels = view.filters.label ?? []
  const jobs = job === undefined ? positive(view.filters.job) : [job]
  const people = positive(view.filters.by)
  return {
    ...(jobs.length > 0 ? { job: jobs } : {}),
    ...(environments.length > 0 ? { environment: environments } : {}),
    ...(labels.length > 0 ? { label: labels } : {}),
    ...(people.length > 0 ? { by: people } : {}),
    ...(query === '' ? {} : { q: query }),
    ...(states.length > 0 ? { state: states } : {}),
    sort: view.sort.key as RunsSort,
    dir: view.sort.direction,
  }
}
