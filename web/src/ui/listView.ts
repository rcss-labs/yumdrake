/** Filtering and sorting of a list: plain functions, no React. The bar and the tables show a ListView; these apply it. */

export type SortDirection = 'asc' | 'desc'

export interface ListSort {
  key: string
  direction: SortDirection
}

export interface ListView {
  q: string
  /** Chosen values per field key; a field without a choice has no entry. */
  filters: Record<string, string[]>
  sort: ListSort
}

/** What a field holds ('order' is a place in a list somebody arranged by hand); it picks the words of the sort directions and the direction a first click sorts in. */
export type FieldKind = 'text' | 'number' | 'time' | 'due' | 'duration' | 'status' | 'order'

type OneOrMany = string | readonly string[] | null | undefined

/** One field of a list. With `values`, `time` or `options` it can be filtered by; with `sort` it can be sorted by. */
export interface ListField<Row> {
  key: string
  label: string
  kind?: FieldKind
  /** The row's value or values to filter by. */
  values?: (row: Row) => OneOrMany
  valueLabel?: (value: string) => string
  /** Rows that every choice of this field keeps, for example a freeze on all jobs when a job is chosen. */
  always?: (row: Row) => boolean
  /** Names the choice "has no value", for example "No folder". Without it such rows have no choice of their own. */
  empty?: string
  /** An ISO time to filter by age ("Last 7 days"). */
  time?: (row: Row) => string | null | undefined
  /** Fixed choices, in this order, instead of the ones found in the rows. For lists the server filters. */
  options?: ListOption[]
  /** The value to sort by; null and undefined come last in both directions. A status gives its rank, problems lowest. */
  sort?: (row: Row) => string | number | null | undefined
}

export interface ListOption {
  value: string
  label: string
  /** How many rows the choice would show; left out when the browser does not hold every row. */
  count?: number
}

export const timeRanges: ListOption[] = [
  { value: '1h', label: 'Last hour' },
  { value: '24h', label: 'Last 24 hours' },
  { value: '7d', label: 'Last 7 days' },
  { value: '30d', label: 'Last 30 days' },
]
const HOUR = 3_600_000
const rangeMs: Record<string, number> = { '1h': HOUR, '24h': 24 * HOUR, '7d': 7 * 24 * HOUR, '30d': 30 * 24 * HOUR }

export interface ApplyOptions<Row> {
  /** More text of a row for the search box to look in, besides its filterable values. */
  text?: (row: Row) => string
  now?: number
}

export const isFilterable = <Row>(field: ListField<Row>) => Boolean(field.values || field.time || field.options)
export const isSortable = <Row>(field: ListField<Row>) => field.sort !== undefined

function valuesOf<Row>(field: ListField<Row>, row: Row): readonly string[] {
  const found = field.values?.(row)
  const list = found === null || found === undefined ? [] : typeof found === 'string' ? [found] : found
  const filled = list.filter((value) => value !== '')
  return filled.length > 0 ? filled : ['']
}

const labelOf = <Row>(field: ListField<Row>, value: string) =>
  value === '' ? (field.empty ?? 'None') : (field.options?.find((option) => option.value === value)?.label ?? field.valueLabel?.(value) ?? value)

/** How a chosen value of a field reads on screen. */
export function choiceLabel<Row>(field: ListField<Row>, value: string): string {
  return field.time ? (timeRanges.find((range) => range.value === value)?.label ?? value) : labelOf(field, value)
}

function matchesField<Row>(field: ListField<Row>, row: Row, chosen: string[], now: number): boolean {
  if (field.time) {
    const span = rangeMs[chosen[0] ?? '']
    if (span === undefined) return true
    const at = Date.parse(field.time(row) ?? '')
    return !Number.isNaN(at) && at <= now && now - at <= span
  }
  if (!field.values || field.always?.(row)) return true
  return valuesOf(field, row).some((value) => chosen.includes(value))
}

function matchesText<Row>(fields: ListField<Row>[], row: Row, q: string, text?: (row: Row) => string): boolean {
  const needle = q.trim().toLowerCase()
  if (needle === '') return true
  if (text?.(row).toLowerCase().includes(needle)) return true
  return fields.some((field) => field.values && valuesOf(field, row).some((value) => value !== '' && labelOf(field, value).toLowerCase().includes(needle)))
}

function filterRows<Row>(rows: readonly Row[], fields: ListField<Row>[], view: ListView, { text, now = Date.now() }: ApplyOptions<Row>): Row[] {
  const chosen = fields.flatMap((field) => {
    const values = view.filters[field.key]
    return values && values.length > 0 ? [{ field, values }] : []
  })
  return rows.filter((row) => matchesText(fields, row, view.q, text) && chosen.every(({ field, values }) => matchesField(field, row, values, now)))
}

/** The rows a view shows, in its order. Rows that compare equal keep the order they came in. */
export function applyListView<Row>(rows: readonly Row[], fields: ListField<Row>[], view: ListView, options: ApplyOptions<Row> = {}): Row[] {
  const left = filterRows(rows, fields, view, options)
  const sortField = fields.find((field) => field.key === view.sort.key)
  const valueOf = sortField?.sort
  if (!valueOf) return left
  const sign = view.sort.direction === 'asc' ? 1 : -1
  const isInstant = sortField.kind === 'time' || sortField.kind === 'due'
  // Times written with different offsets or precision do not sort as text; an empty or unreadable one has no place.
  const sortValue = (row: Row) => {
    const value = valueOf(row) ?? null
    if (!isInstant || typeof value !== 'string') return value
    const instant = Date.parse(value)
    return Number.isNaN(instant) ? null : instant
  }
  return left
    .map((row) => ({ row, value: sortValue(row) }))
    .sort((a, b) => {
      if (a.value === null || b.value === null) return Number(a.value === null) - Number(b.value === null)
      const order =
        typeof a.value === 'string' && typeof b.value === 'string'
          ? a.value.localeCompare(b.value, undefined, { sensitivity: 'base', numeric: true })
          : Number(a.value) - Number(b.value)
      return order * sign
    })
    .map(({ row }) => row)
}

/** The choices of a field's filter, each with the number of rows it would show while the other filters stay on. */
export function optionsOf<Row>(rows: readonly Row[], fields: ListField<Row>[], view: ListView, key: string, options: ApplyOptions<Row> = {}): ListOption[] {
  const field = fields.find((candidate) => candidate.key === key)
  if (!field) return []
  const now = options.now ?? Date.now()
  const others = filterRows(rows, fields, { ...view, filters: { ...view.filters, [key]: [] } }, { ...options, now })
  const withCount = (option: ListOption) => ({ ...option, count: others.filter((row) => matchesField(field, row, [option.value], now)).length })
  if (field.time) return timeRanges.map(withCount)
  if (field.options) return field.values ? field.options.map(withCount) : field.options
  const found = new Set(rows.flatMap((row) => valuesOf(field, row)))
  if (field.empty === undefined) found.delete('')
  for (const value of view.filters[key] ?? []) found.add(value)
  return [...found]
    .map((value) => ({ value, label: labelOf(field, value) }))
    .sort((a, b) => Number(a.value === '') - Number(b.value === '') || a.label.localeCompare(b.label, undefined, { numeric: true }))
    .map(withCount)
}

export function sortWords<Row>(field: ListField<Row>): Record<SortDirection, string> {
  switch (field.kind) {
    case 'number':
      return { asc: 'Lowest first', desc: 'Highest first' }
    case 'time':
      return { asc: 'Oldest first', desc: 'Newest first' }
    case 'due':
      return { asc: 'Earliest first', desc: 'Latest first' }
    case 'duration':
      return { asc: 'Shortest first', desc: 'Longest first' }
    case 'order':
      return { asc: 'First to last', desc: 'Last to first' }
    case 'status':
      return { asc: 'Problems first', desc: 'Problems last' }
    default:
      return { asc: 'A to Z', desc: 'Z to A' }
  }
}

export function firstDirection<Row>(field: ListField<Row> | undefined): SortDirection {
  return field?.kind === 'number' || field?.kind === 'time' || field?.kind === 'duration' ? 'desc' : 'asc'
}

/** The sort after a click on a column header. */
export function toggleSort<Row>(fields: ListField<Row>[], current: ListSort, key: string): ListSort {
  if (current.key === key) return { key, direction: current.direction === 'asc' ? 'desc' : 'asc' }
  return { key, direction: firstDirection(fields.find((field) => field.key === key)) }
}

/** The order the rows came in, as a field to sort by: the default of a list whose usual order no other field gives. */
export function usualOrder<Row>(rows: readonly Row[]): ListField<Row> {
  const places = new Map(rows.map((row, place) => [row, place]))
  return { key: 'usual', label: 'Usual order', kind: 'order', sort: (row) => places.get(row) }
}
export const usualSort: ListSort = { key: 'usual', direction: 'asc' }

export const sameSort = (a: ListSort, b: ListSort) => a.key === b.key && a.direction === b.direction
export const isFiltered = (view: ListView) => view.q.trim() !== '' || Object.values(view.filters).some((values) => values.length > 0)

/** The view with other chosen values for one field. */
export function withFilter(view: ListView, key: string, values: string[]): ListView {
  const filters = { ...view.filters }
  if (values.length > 0) filters[key] = values
  else delete filters[key]
  return { ...view, filters }
}

/** Reads a view from the address: `?q=&<field>=&<field>=&sort=&dir=`, each name after `prefix`. */
export function readListView<Row>(params: URLSearchParams, fields: ListField<Row>[], defaultSort: ListSort, prefix = ''): ListView {
  const filters: Record<string, string[]> = {}
  for (const field of fields) {
    if (!isFilterable(field)) continue
    const values = params.getAll(prefix + field.key)
    if (values.length > 0) filters[field.key] = field.time ? values.slice(0, 1) : [...new Set(values)]
  }
  const key = params.get(`${prefix}sort`)
  const field = fields.find((candidate) => candidate.key === key && isSortable(candidate))
  const dir = params.get(`${prefix}dir`)
  const sort: ListSort = field ? { key: field.key, direction: dir === 'asc' || dir === 'desc' ? dir : firstDirection(field) } : defaultSort
  return { q: params.get(`${prefix}q`) ?? '', filters, sort }
}

/** A copy of the address parameters that holds the view; defaults are left out and other parameters stay. */
export function writeListView<Row>(params: URLSearchParams, view: ListView, fields: ListField<Row>[], defaultSort: ListSort, prefix = ''): URLSearchParams {
  const next = new URLSearchParams(params)
  for (const name of ['q', 'sort', 'dir', ...fields.filter(isFilterable).map((field) => field.key)]) next.delete(prefix + name)
  if (view.q !== '') next.set(`${prefix}q`, view.q)
  for (const field of fields) for (const value of view.filters[field.key] ?? []) next.append(prefix + field.key, value)
  if (!sameSort(view.sort, defaultSort)) {
    next.set(`${prefix}sort`, view.sort.key)
    next.set(`${prefix}dir`, view.sort.direction)
  }
  return next
}

/** One section's own choices, on top of the main view. Without a sort it follows the main one. */
export interface SectionChoice {
  filters: Record<string, string[]>
  sort?: ListSort
}

export const sectionView = (choice: SectionChoice | undefined, main: ListView): ListView => ({
  q: '',
  filters: choice?.filters ?? {},
  sort: choice?.sort ?? main.sort,
})
