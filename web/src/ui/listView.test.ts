import { describe, expect, it } from 'vitest'
import { applyListView, optionsOf, readListView, sectionView, sortWords, toggleSort, writeListView, type ListField, type ListView } from './listView'

interface Row {
  name: string
  env: string[]
  state: string
  at: string | null
  size: number | null
}

const now = Date.parse('2026-12-27T12:00:00Z')
const rows: Row[] = [
  { name: 'billing', env: ['prod-us', 'prod-eu'], state: 'failed', at: '2026-12-27T11:30:00Z', size: 3 },
  { name: 'Accounts', env: ['staging'], state: 'succeeded', at: '2026-12-20T12:00:01Z', size: null },
  { name: 'search', env: [], state: 'succeeded', at: null, size: 10 },
]
const rank: Record<string, number> = { failed: 0, succeeded: 1 }
const fields: ListField<Row>[] = [
  { key: 'name', label: 'Name', sort: (row) => row.name },
  { key: 'env', label: 'Environment', values: (row) => row.env, empty: 'None' },
  { key: 'status', label: 'Status', kind: 'status', values: (row) => row.state, valueLabel: (value) => value.toUpperCase(), sort: (row) => rank[row.state] },
  { key: 'at', label: 'When', kind: 'time', time: (row) => row.at, sort: (row) => row.at },
  { key: 'size', label: 'Size', kind: 'number', sort: (row) => row.size },
]
const base: ListView = { q: '', filters: {}, sort: { key: 'name', direction: 'asc' } }
const names = (view: Partial<ListView>) => applyListView(rows, fields, { ...base, ...view }, { text: (row) => row.name, now }).map((row) => row.name)

describe('applyListView', () => {
  it('sorts text without regard to case, and keeps rows without a value last in both directions', () => {
    expect(names({})).toEqual(['Accounts', 'billing', 'search'])
    expect(names({ sort: { key: 'size', direction: 'asc' } })).toEqual(['billing', 'search', 'Accounts'])
    expect(names({ sort: { key: 'size', direction: 'desc' } })).toEqual(['search', 'billing', 'Accounts'])
  })

  it('sorts times by the instant they name, and keeps empty or unreadable ones last in both directions', () => {
    const stamps: Row[] = [
      { name: 'late', env: [], state: 'x', at: '2026-12-27T10:00:00+02:00', size: null },
      { name: 'none', env: [], state: 'x', at: '', size: null },
      { name: 'early', env: [], state: 'x', at: '2026-12-27T09:00:00Z', size: null },
      { name: 'odd', env: [], state: 'x', at: 'not a time', size: null },
    ]
    const order = (direction: 'asc' | 'desc') => applyListView(stamps, fields, { ...base, sort: { key: 'at', direction } }, { now }).map((row) => row.name)
    // 10:00+02:00 is 08:00Z, before 09:00Z, although its text sorts after.
    expect(order('asc')).toEqual(['late', 'early', 'none', 'odd'])
    expect(order('desc')).toEqual(['early', 'late', 'none', 'odd'])
  })

  it('keeps a row that has any chosen value of a filter, and needs every filter to match', () => {
    expect(names({ filters: { env: ['prod-eu', 'staging'] } })).toEqual(['Accounts', 'billing'])
    expect(names({ filters: { env: ['prod-eu', 'staging'], status: ['failed'] } })).toEqual(['billing'])
  })

  it('finds rows without a value through the field\'s empty choice', () => {
    expect(names({ filters: { env: [''] } })).toEqual(['search'])
  })

  it('keeps only times inside the chosen span', () => {
    expect(names({ filters: { at: ['1h'] } })).toEqual(['billing'])
    expect(names({ filters: { at: ['7d'] } })).toEqual(['Accounts', 'billing'])
  })

  it('searches the given text and every filterable value', () => {
    expect(names({ q: ' BILL ' })).toEqual(['billing'])
    expect(names({ q: 'staging' })).toEqual(['Accounts'])
  })
})

describe('optionsOf', () => {
  it('counts what each choice would show with the other filters still on, and keeps a chosen value that no row has', () => {
    const view = { ...base, filters: { status: ['succeeded'], env: ['gone'] } }
    expect(optionsOf(rows, fields, view, 'env', { now })).toEqual([
      { value: 'gone', label: 'gone', count: 0 },
      { value: 'prod-eu', label: 'prod-eu', count: 0 },
      { value: 'prod-us', label: 'prod-us', count: 0 },
      { value: 'staging', label: 'staging', count: 1 },
      { value: '', label: 'None', count: 1 },
    ])
  })
})

describe('the address', () => {
  const read = (query: string, prefix = '') => readListView(new URLSearchParams(query), fields, base.sort, prefix)

  it('round-trips a view and leaves other parameters alone', () => {
    const view: ListView = { q: 'a b', filters: { env: ['prod-us', 'staging'] }, sort: { key: 'size', direction: 'desc' } }
    const params = writeListView(new URLSearchParams('tab=users&q=old&env=old'), view, fields, base.sort)
    expect(params.get('tab')).toBe('users')
    expect(readListView(params, fields, base.sort)).toEqual(view)
  })

  it('writes nothing for the default view, and ignores a sort it does not know', () => {
    expect(writeListView(new URLSearchParams('q=x&sort=size&dir=desc'), base, fields, base.sort).toString()).toBe('')
    expect(read('sort=env&dir=up').sort).toEqual(base.sort)
  })

  it('keeps lists with different prefixes apart', () => {
    const params = writeListView(new URLSearchParams('env=staging'), { ...base, filters: { env: ['prod-us'] } }, fields, base.sort, 'ended-')
    expect(readListView(params, fields, base.sort, 'ended-').filters).toEqual({ env: ['prod-us'] })
    expect(readListView(params, fields, base.sort).filters).toEqual({ env: ['staging'] })
  })
})

it('starts a new sort in the useful direction and flips the current one', () => {
  expect(toggleSort(fields, base.sort, 'name')).toEqual({ key: 'name', direction: 'desc' })
  expect(toggleSort(fields, base.sort, 'at')).toEqual({ key: 'at', direction: 'desc' })
  expect(toggleSort(fields, base.sort, 'status')).toEqual({ key: 'status', direction: 'asc' })
})

it('names the directions in words', () => {
  expect(sortWords(fields[3]!)).toEqual({ asc: 'Oldest first', desc: 'Newest first' })
  expect(sortWords({ key: 'order', label: 'As in git', kind: 'order' })).toEqual({ asc: 'First to last', desc: 'Last to first' })
  expect(sortWords(fields[2]!)).toEqual({ asc: 'Problems first', desc: 'Problems last' })
})

it('lets a section keep the main order until it has its own', () => {
  const main = { ...base, q: 'x', sort: { key: 'size', direction: 'desc' } as const }
  expect(sectionView(undefined, main)).toEqual({ q: '', filters: {}, sort: main.sort })
  expect(sectionView({ filters: { env: ['staging'] }, sort: base.sort }, main)).toEqual({ q: '', filters: { env: ['staging'] }, sort: base.sort })
})
