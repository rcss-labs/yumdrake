import type { ReactNode } from 'react'
import { cx } from './classnames'
import { Chevron, Cross, OptionList, SortChoices, sortText } from './FilterMenus'
import { choiceLabel, isFilterable, isSortable, optionsOf, withFilter } from './listView'
import { Popover } from './Popover'
import { SearchBox } from './SearchBox'
import type { ListViewState } from './useListView'
import './FilterBar.css'
import './Segmented.css'

export interface FilterBarProps<Row> {
  list: ListViewState<Row>
  /** Every row before filtering: the choices and their counts come from these. A list the server filters passes none and gives its fields `options`. */
  rows?: readonly Row[]
  /** How many rows are shown now. */
  shown: number
  /** How many there are without filters; the number of `rows` when left out. Null when it is not known. */
  total?: number | null
  /** One and many: ['run', 'runs']. */
  noun: [string, string]
  /** Left out, the bar has no search box: for a page whose data cannot be searched by text. */
  searchLabel?: string
  /** More controls, before the sort button, such as a Table or Tiles switch. */
  children?: ReactNode
  /** More to reset than this list, such as the choices of its sections. */
  alsoChanged?: boolean
  onReset?: () => void
}

/** Search, one dropdown per filter, the count, Reset and Sort: the same bar above every list. */
export function FilterBar<Row>({ list, rows = [], shown, total = rows.length, noun, searchLabel, children, alsoChanged = false, onReset }: FilterBarProps<Row>) {
  const { fields, view, setView, text } = list
  const name = (count: number) => `${count.toLocaleString('en-US')} ${count === 1 ? noun[0] : noun[1]}`
  const count = total === null || total === shown ? name(shown) : `${shown.toLocaleString('en-US')} of ${name(total)}`
  return (
    <div className="ui-filterbar" role="group" aria-label="Filter and sort">
      {searchLabel !== undefined && (
        <SearchBox className="ui-filterbar-search" label={searchLabel} value={view.q} onChange={(q) => setView({ ...view, q })} />
      )}
      {fields.filter(isFilterable).map((field) => {
        const chosen = view.filters[field.key] ?? []
        const on = chosen.length > 0
        return (
          <span key={field.key} className={cx('ui-filter', on && 'ui-filter-on')}>
            <Popover
              title={field.label}
              trigger={
                <>
                  <span>{field.label}</span> {on && <b>{chosen.length === 1 ? choiceLabel(field, chosen[0]!) : `${chosen.length} chosen`}</b>}
                  <Chevron />
                </>
              }
            >
              <OptionList
                options={optionsOf(rows, fields, view, field.key, { text })}
                chosen={chosen}
                single={field.time !== undefined}
                onChange={(values) => setView(withFilter(view, field.key, values))}
              />
            </Popover>
            {on && (
              <button type="button" className="ui-filter-clear" aria-label={`Remove the filter ${field.label}`} onClick={() => setView(withFilter(view, field.key, []))}>
                <Cross />
              </button>
            )}
          </span>
        )
      })}
      <div className="ui-filterbar-end">
        <span className="ui-filterbar-count num" role="status">
          {count}
        </span>
        {(list.changed || alsoChanged) && (
          <button
            type="button"
            className="ui-filterbar-reset"
            onClick={() => {
              list.reset()
              onReset?.()
            }}
          >
            Reset
          </button>
        )}
        <span className="ui-filterbar-right">
          {children}
          {fields.some(isSortable) && (
            <span className="ui-filter">
              <Popover
                title="Sort by"
                trigger={
                  <>
                    <span>Sort:</span> <b>{sortText(fields, view.sort)}</b>
                    <Chevron />
                  </>
                }
              >
                <SortChoices fields={fields} sort={view.sort} onChange={(sort) => setView({ ...view, sort })} />
              </Popover>
            </span>
          )}
        </span>
      </div>
    </div>
  )
}
