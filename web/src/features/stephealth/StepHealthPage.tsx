import { useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import type { StepHealthRow } from '../../api/types'
import { DataTable, ErrorState, Loading, PageHeader, Segmented, Select, Tag, formatDuration } from '../../ui'
import type { DataColumn } from '../../ui'
import { useInventory } from '../inventory/queries'
import { FailingRunsPanel } from './FailingRunsPanel'
import { useStepHealth } from './queries'
import type { StepHealthScope } from './queries'
import './stephealth.css'

const periods = [7, 14, 30]
const defaultPeriod = 14

type SortKey = keyof Pick<
  StepHealthRow,
  'use' | 'service' | 'attempts' | 'failure_rate' | 'pass_on_retry_rate' | 'median_seconds' | 'p90_seconds' | 'time_lost_seconds'
>
interface Sort {
  key: SortKey
  direction: 'asc' | 'desc'
}
interface Selection {
  use: string
  service: string
}

const textKeys: SortKey[] = ['use', 'service']
const defaultSort: Sort = { key: 'time_lost_seconds', direction: 'desc' }
const percent = (rate: number) => `${Math.round(rate * 100)}%`
const duration = (seconds: number | null) => (seconds === null ? '—' : formatDuration(seconds * 1000))

/** Nulls sort last in both directions; ties keep the server's order (the caller sorts a copy). */
function compareRows(a: StepHealthRow, b: StepHealthRow, sort: Sort): number {
  const x = a[sort.key]
  const y = b[sort.key]
  if (x === null && y === null) return 0
  if (x === null) return 1
  if (y === null) return -1
  const order = typeof x === 'string' && typeof y === 'string' ? x.localeCompare(y) : Number(x) - Number(y)
  return sort.direction === 'asc' ? order : -order
}

export function StepHealthPage() {
  const [params, setParams] = useSearchParams()
  const [sort, setSort] = useState<Sort>(defaultSort)
  const [selected, setSelected] = useState<Selection | null>(null)
  const label = params.get('label') ?? ''
  const environment = params.get('environment') ?? ''
  const requested = Number(params.get('days'))
  const days = periods.includes(requested) ? requested : defaultPeriod
  const scope: StepHealthScope = { label, environment, days }
  const health = useStepHealth(scope)
  const inventory = useInventory()

  const inventoryEnvironments = inventory.data?.environments ?? []
  const labels = Array.from(new Set(inventoryEnvironments.map((item) => item.label)))
  const labelOptions = [{ value: '', label: 'All environments' }, ...labels.map((name) => ({ value: name, label: name }))]
  const environmentNames = inventoryEnvironments
    .filter((item) => label === '' || item.label === label)
    .map((item) => item.name)

  function change(name: 'label' | 'environment' | 'days', value: string) {
    const next = new URLSearchParams(params)
    if (value === '' || (name === 'days' && value === String(defaultPeriod))) next.delete(name)
    else next.set(name, value)
    if (name === 'label') next.delete('environment')
    setParams(next, { replace: true })
    setSelected(null)
  }

  function sortBy(key: SortKey) {
    setSort((current) =>
      current.key === key
        ? { key, direction: current.direction === 'asc' ? 'desc' : 'asc' }
        : { key, direction: textKeys.includes(key) ? 'asc' : 'desc' },
    )
  }

  function sortHeader(key: SortKey, text: string) {
    const sorted = sort.key === key
    const arrow = sorted ? (sort.direction === 'asc' ? ' ▲' : ' ▼') : ''
    const spoken = sorted ? (sort.direction === 'asc' ? ', sorted ascending' : ', sorted descending') : ''
    return (
      <button type="button" className="sh-sort" onClick={() => sortBy(key)}>
        {text}
        <span aria-hidden="true">{arrow}</span>
        {sorted && <span className="sh-sr">{spoken}</span>}
      </button>
    )
  }

  function toggleRow(row: StepHealthRow) {
    setSelected((current) => (current?.use === row.use && current.service === row.service ? null : { use: row.use, service: row.service }))
  }

  const isSelected = (row: StepHealthRow) => selected?.use === row.use && selected.service === row.service

  const columns: DataColumn<StepHealthRow>[] = [
    {
      key: 'use',
      header: sortHeader('use', 'Step type'),
      render: (row) => (
        <>
          <button type="button" className="sh-open" aria-expanded={isSelected(row)} onClick={() => toggleRow(row)}>
            {row.use}
          </button>
          {row.flaky && (
            <Tag className="sh-flaky" title="Failed, then passed when run again with nothing changed">
              Flaky
            </Tag>
          )}
        </>
      ),
    },
    { key: 'service', header: sortHeader('service', 'Service'), render: (row) => (row.service === '' ? 'no service' : row.service) },
    { key: 'attempts', header: sortHeader('attempts', 'Attempts'), render: (row) => row.attempts },
    { key: 'failure_rate', header: sortHeader('failure_rate', 'Failure rate'), render: (row) => percent(row.failure_rate) },
    {
      key: 'pass_on_retry_rate',
      header: sortHeader('pass_on_retry_rate', 'Passed on retry'),
      render: (row) => (row.pass_on_retry_rate === null ? '—' : `${percent(row.pass_on_retry_rate)} of ${row.retried}`),
    },
    { key: 'median_seconds', header: sortHeader('median_seconds', 'Median'), render: (row) => duration(row.median_seconds) },
    { key: 'p90_seconds', header: sortHeader('p90_seconds', 'p90'), render: (row) => duration(row.p90_seconds) },
    {
      key: 'time_lost_seconds',
      header: sortHeader('time_lost_seconds', 'Time lost'),
      render: (row) => formatDuration(row.time_lost_seconds * 1000),
    },
  ]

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
  const header = (
    <PageHeader
      title="Step health"
      lead="Which steps fail, which pass when run again with nothing changed, and how much time that costs."
      actions={filters}
    />
  )

  if (health.isPending) {
    return (
      <div className="page-fit sh-page">
        {header}
        <Loading />
      </div>
    )
  }
  if (health.isError) {
    return (
      <div className="page-fit sh-page">
        {header}
        <ErrorState error={health.error} onRetry={() => void health.refetch()} />
      </div>
    )
  }

  const stale = health.isPlaceholderData
  const rows = [...health.data.steps].sort((a, b) => compareRows(a, b, sort))

  return (
    <div className="page-fit sh-page">
      {header}
      <div className={stale ? 'sh-body sh-stale' : 'sh-body'} aria-busy={stale}>
        <DataTable
          columns={columns}
          rows={rows}
          rowKey={(row) => `${row.use}/${row.service}`}
          label="Step health"
          empty={<p className="sh-empty">No steps ran in this period</p>}
          rowKind={(row) => (isSelected(row) ? 'selected' : undefined)}
        />
        {selected && (
          <FailingRunsPanel scope={scope} use={selected.use} service={selected.service} onClose={() => setSelected(null)} />
        )}
      </div>
    </div>
  )
}
