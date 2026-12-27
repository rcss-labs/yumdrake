import type { ReactNode } from 'react'
import { useSearchParams } from 'react-router-dom'
import type { StepBreakdownBy } from '../../api/types'
import { Segmented, Select } from '../../ui'
import { useInventory } from '../inventory/queries'
import type { StepHealthScope } from './queries'
import { StepRunsView } from './StepRunsView'
import { StepTypeView } from './StepTypeView'
import { StepTypesView } from './StepTypesView'
import './stephealth.css'

const periods = [7, 14, 30]
const defaultPeriod = 14

/** The parts of the address that say which level is open, besides the filters. null removes one. */
export interface LevelPatch {
  use?: string | null
  by?: StepBreakdownBy | null
  group?: string | null
  show?: string | null
}

/** What every level needs of the page: the filters in use, and links and moves to other levels that keep them. */
export interface Navigation {
  scope: StepHealthScope
  filters: ReactNode
  /** The address of a level, keeping the filters. */
  href: (patch: LevelPatch) => string
  /** Moves to a level; `replace` for a change of view within the level (the toggles). */
  go: (patch: LevelPatch, replace?: boolean) => void
}

function withPatch(params: URLSearchParams, patch: LevelPatch): URLSearchParams {
  const next = new URLSearchParams(params)
  const changed = new Set<string>()
  for (const name of ['use', 'by', 'group', 'show'] as const) {
    if (!(name in patch)) continue
    const value = patch[name]
    const before = params.get(name)
    if (value === null || value === undefined || (name === 'by' && value === 'service')) next.delete(name)
    else next.set(name, value)
    if (next.get(name) !== before && !(name === 'by' && before === 'service' && next.get(name) === null)) changed.add(name)
  }
  // A list's own filters and sort describe the rows of one level: the groups of a step type, the runs of a group.
  const forget = (prefix: string) => [...next.keys()].filter((key) => key.startsWith(prefix)).forEach((key) => next.delete(key))
  if (changed.has('use') || changed.has('by')) forget('groups-')
  if (changed.has('use') || changed.has('by') || changed.has('group')) forget('runs-')
  return next
}

export function StepHealthPage() {
  const [params, setParams] = useSearchParams()
  const label = params.get('label') ?? ''
  const environment = params.get('environment') ?? ''
  const requested = Number(params.get('days'))
  const days = periods.includes(requested) ? requested : defaultPeriod
  const scope: StepHealthScope = { label, environment, days }
  const inventory = useInventory()

  const inventoryEnvironments = inventory.data?.environments ?? []
  const labels = Array.from(new Set(inventoryEnvironments.map((item) => item.label)))
  const labelOptions = [{ value: '', label: 'All environments' }, ...labels.map((name) => ({ value: name, label: name }))]
  const environmentNames = inventoryEnvironments.filter((item) => label === '' || item.label === label).map((item) => item.name)

  // A filter changes what every level shows, so it stays on the open level; the level's own view is kept in the address.
  function change(name: 'label' | 'environment' | 'days', value: string) {
    const next = new URLSearchParams(params)
    if (value === '' || (name === 'days' && value === String(defaultPeriod))) next.delete(name)
    else next.set(name, value)
    if (name === 'label') next.delete('environment')
    setParams(next, { replace: true })
  }

  const filters = (
    <div className="sh-filters">
      <Segmented label="Environment label" options={labelOptions} value={label} onChange={(value) => change('label', value)} />
      <Select aria-label="Environment" size="sm" value={environment} onChange={(event) => change('environment', event.target.value)}>
        <option value="">All environments</option>
        {environmentNames.map((name) => (
          <option key={name} value={name}>
            {name}
          </option>
        ))}
      </Select>
      <Select aria-label="Period" size="sm" value={String(days)} onChange={(event) => change('days', event.target.value)}>
        {periods.map((period) => (
          <option key={period} value={period}>
            {period} days
          </option>
        ))}
      </Select>
    </div>
  )

  const nav: Navigation = {
    scope,
    filters,
    href: (patch) => {
      const search = withPatch(params, patch).toString()
      return search === '' ? '/step-health' : `/step-health?${search}`
    },
    go: (patch, replace = false) => setParams(withPatch(params, patch), { replace }),
  }

  const use = params.get('use') ?? ''
  if (use === '') return <StepTypesView nav={nav} />
  const by: StepBreakdownBy = params.get('by') === 'job' ? 'job' : 'service'
  const group = params.get('group')
  if (group === null) return <StepTypeView nav={nav} use={use} by={by} />
  return <StepRunsView nav={nav} use={use} by={by} group={group} onlyProblems={params.get('show') === 'problems'} />
}
