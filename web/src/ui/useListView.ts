import { useCallback } from 'react'
import { useSearchParams } from 'react-router-dom'
import { applyListView, isFiltered, readListView, sameSort, toggleSort, writeListView, type ListField, type ListSort, type ListView } from './listView'

export interface ListViewOptions<Row> {
  fields: ListField<Row>[]
  defaultSort: ListSort
  /** More text of a row for the search box to look in. */
  text?: (row: Row) => string
  /** Goes before every parameter name, for a page with more than one list. */
  prefix?: string
}

export interface ListViewState<Row> {
  fields: ListField<Row>[]
  text?: (row: Row) => string
  view: ListView
  setView: (view: ListView) => void
  /** The rows the view shows, in its order. For a list the server filters, send `view` to it instead. */
  apply: (rows: readonly Row[]) => Row[]
  filtered: boolean
  /** Filtered, or not in the default order. */
  changed: boolean
  reset: () => void
  /** For DataTable's `sorting`. */
  sorting: { sort: ListSort; onSort: (key: string) => void }
}

/** The filters and the order of a list, kept in the address so that a link or a reload shows the same list. */
export function useListView<Row>({ fields, defaultSort, text, prefix = '' }: ListViewOptions<Row>): ListViewState<Row> {
  const [params, setParams] = useSearchParams()
  const view = readListView(params, fields, defaultSort, prefix)
  const setView = (next: ListView) => setParams((current) => writeListView(current, next, fields, defaultSort, prefix), { replace: true })
  const apply = useCallback((rows: readonly Row[]) => applyListView(rows, fields, view, { text }), [fields, text, view])
  const filtered = isFiltered(view)
  return {
    fields,
    text,
    view,
    setView,
    apply,
    filtered,
    changed: filtered || !sameSort(view.sort, defaultSort),
    reset: () => setView({ q: '', filters: {}, sort: defaultSort }),
    sorting: { sort: view.sort, onSort: (key) => setView({ ...view, sort: toggleSort(fields, view.sort, key) }) },
  }
}
