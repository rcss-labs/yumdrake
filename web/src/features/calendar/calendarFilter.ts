import type { CalendarResponse, EnvironmentSummary } from '../../api/types'

export type EntryType = 'run' | 'occurrence' | 'freeze' | 'window'

export const entryTypeLabels: Record<string, string> = {
  run: 'Run',
  occurrence: 'Scheduled run',
  freeze: 'Freeze',
  window: 'Change window',
}

/** One thing on the calendar in the shape the filter bar works on; `source` is what goes back into the grid. */
export interface CalendarRow {
  type: EntryType
  /** Job ids; none for a window, or for a freeze that covers every job: those apply to whichever job is chosen. */
  jobs: string[]
  environment: string
  label: string
  text: string
  source:
    | { type: 'run'; value: CalendarResponse['runs'][number] }
    | { type: 'occurrence'; value: CalendarResponse['occurrences'][number] }
    | { type: 'freeze'; value: CalendarResponse['freezes'][number] }
    | {
        type: 'window'
        value: NonNullable<CalendarResponse['change_windows']>[number]
      }
}

export function calendarRows(data: CalendarResponse): CalendarRow[] {
  return [
    ...data.runs.map((run): CalendarRow => ({
      type: 'run',
      jobs: [run.job_id],
      environment: run.environment,
      label: run.label,
      text: `${run.job_title} ${run.job_id} #${run.id}`,
      source: { type: 'run', value: run },
    })),
    ...data.occurrences.map((item): CalendarRow => ({
      type: 'occurrence',
      jobs: [item.job_id],
      environment: item.environment,
      label: item.label,
      text: `${item.name} ${item.job_title} ${item.job_id}`,
      source: { type: 'occurrence', value: item },
    })),
    ...data.freezes.map((freeze): CalendarRow => ({
      type: 'freeze',
      jobs: freeze.jobs,
      environment: freeze.environment,
      label: freeze.label,
      text: freeze.reason,
      source: { type: 'freeze', value: freeze },
    })),
    ...(data.change_windows ?? []).map((window): CalendarRow => ({
      type: 'window',
      jobs: [],
      environment: window.environment,
      label: window.label,
      text: `${window.name} ${window.description}`,
      source: { type: 'window', value: window },
    })),
  ]
}

/**
 * Keeps the rows of the chosen environments and labels. A change window that names a label reaches every environment with it.
 * Without the inventory (`null`: it could not be read) the environment of a window that names only a label, and the label of an
 * entry that names only an environment, cannot be told: such an entry stays rather than being dropped on a guess.
 */
export function keepChosen(rows: CalendarRow[], environments: string[], labels: string[], inventory: EnvironmentSummary[] | null): CalendarRow[] {
  const known = inventory ?? []
  const labelOfEnvironment = new Map(known.map((item) => [item.name, item.label]))
  const environmentsOfLabel = (label: string) => known.filter((item) => item.label === label).map((item) => item.name)
  return rows.filter((row) => {
    const envsUnknown = inventory === null && row.environment === ''
    const labelsUnknown = inventory === null && row.label === ''
    const envs = row.environment === '' ? environmentsOfLabel(row.label) : [row.environment]
    const labelsOfRow = row.label === '' ? [labelOfEnvironment.get(row.environment) ?? ''] : [row.label]
    if (environments.length > 0 && !envsUnknown && !envs.some((name) => environments.includes(name))) return false
    return labels.length === 0 || labelsUnknown || labelsOfRow.some((name) => labels.includes(name))
  })
}

/** The response with only these rows, in the order they came in. */
export function withRows(data: CalendarResponse, rows: CalendarRow[]): CalendarResponse {
  const sources = rows.map((row) => row.source)
  return {
    ...data,
    runs: sources.flatMap((source) => (source.type === 'run' ? [source.value] : [])),
    occurrences: sources.flatMap((source) => (source.type === 'occurrence' ? [source.value] : [])),
    freezes: sources.flatMap((source) => (source.type === 'freeze' ? [source.value] : [])),
    change_windows: sources.flatMap((source) => (source.type === 'window' ? [source.value] : [])),
  }
}
