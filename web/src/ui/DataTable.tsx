import type { ComponentPropsWithoutRef, Key, ReactNode } from 'react'
import { cx } from './classnames'
import type { ListSort } from './listView'
import './DataTable.css'

export interface TableSorting {
  sort: ListSort
  onSort: (key: string) => void
}

export interface DataColumn<Row> {
  key: string
  header: ReactNode
  render: (row: Row) => ReactNode
  // The field a click on this header sorts by; needs `sorting` on the table.
  sortKey?: string
  className?: string
}

export interface DataTableProps<Row> extends Omit<ComponentPropsWithoutRef<'div'>, 'children'> {
  columns: DataColumn<Row>[]
  rows: Row[]
  rowKey: (row: Row) => Key
  // Accessible name of the table.
  label: string
  // Shown instead of the table when there are no rows.
  empty: ReactNode
  minWidth?: number | string
  // The current order and what a click on a sortable header does (see useListView).
  sorting?: TableSorting
  // "group" renders the row as one heading cell spanning every column (using the
  // first column's render); "selected" highlights it.
  rowKind?: (row: Row) => 'group' | 'selected' | undefined
}

/** A column header that sorts on click. DataTable makes its own; this is for tables written by hand. */
export function SortHeader({ header, sortKey, sorting, className }: { header: ReactNode; sortKey: string; sorting: TableSorting; className?: string }) {
  const direction = sorting.sort.key === sortKey ? sorting.sort.direction : undefined
  return (
    <th scope="col" className={className} aria-sort={direction && (direction === 'asc' ? 'ascending' : 'descending')}>
      <button type="button" className={cx('ui-table-sort', direction && 'ui-table-sort-on')} onClick={() => sorting.onSort(sortKey)}>
        {header}
        <svg viewBox="0 0 24 24" aria-hidden="true">
          <path d={direction === 'desc' ? 'M12 5v14M6 13l6 6 6-6' : 'M12 19V5M6 11l6-6 6 6'} />
        </svg>
      </button>
    </th>
  )
}

export function DataTable<Row>({ columns, rows, rowKey, label, empty, minWidth, sorting, rowKind, className, ...rest }: DataTableProps<Row>) {
  return (
    <div className={cx('ui-table-scroll', className)} {...rest}>
      {rows.length === 0 ? (
        empty
      ) : (
        <table className="ui-table" aria-label={label} style={minWidth === undefined ? undefined : { minWidth }}>
          <thead>
            <tr>
              {columns.map((column) => {
                const sortKey = sorting && column.sortKey
                if (!sortKey) {
                  return (
                    <th key={column.key} scope="col" className={column.className}>
                      {column.header}
                    </th>
                  )
                }
                return <SortHeader key={column.key} header={column.header} sortKey={sortKey} sorting={sorting} className={column.className} />
              })}
            </tr>
          </thead>
          <tbody>
            {rows.map((row) => {
              const kind = rowKind?.(row)
              const first = columns[0]
              if (kind === 'group' && first) {
                return (
                  <tr key={rowKey(row)} className="ui-row-group">
                    <td colSpan={columns.length}>{first.render(row)}</td>
                  </tr>
                )
              }
              return (
                <tr key={rowKey(row)} className={kind === 'selected' ? 'ui-row-selected' : undefined}>
                  {columns.map((column) => (
                    <td key={column.key} className={column.className}>
                      {column.render(row)}
                    </td>
                  ))}
                </tr>
              )
            })}
          </tbody>
        </table>
      )}
    </div>
  )
}
