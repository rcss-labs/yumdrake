import { cx } from './classnames'
import { Chevron, Cross, OptionList, SortChoices, sortText } from './FilterMenus'
import { isFilterable, optionsOf, sectionView, withFilter, type ListField, type ListView, type SectionChoice } from './listView'
import { Popover } from './Popover'
import './FilterBar.css'
import './Segmented.css'

export interface SectionControlsProps<Row> {
  /** The section's name, for the names of its buttons. */
  name: string
  fields: ListField<Row>[]
  /** The section's rows after the main filters. */
  rows: readonly Row[]
  /** The view the section follows until it has its own sort. Without a main bar leave it out, and give `choice` a sort. */
  main?: ListView
  choice: SectionChoice | undefined
  /** Undefined when the section follows the main view again. */
  onChange: (choice: SectionChoice | undefined) => void
}

/** Filter and Sort for one section of a list. They narrow and reorder that section only, on top of the main bar. */
export function SectionControls<Row>({ name, fields, rows, main, choice, onChange }: SectionControlsProps<Row>) {
  const view = sectionView(choice, main ?? { q: '', filters: {}, sort: { key: '', direction: 'asc' } })
  const chosen = Object.values(view.filters).flat().length
  const change = (next: SectionChoice) => onChange(next.sort || Object.keys(next.filters).length > 0 ? next : undefined)
  const setFilters = (filters: Record<string, string[]>) => change({ ...choice, filters })
  return (
    <div className="ui-section-controls">
      <span className={cx('ui-filter', chosen > 0 && 'ui-filter-on')}>
        <Popover
          title={`Filter ${name}`}
          label={chosen > 0 ? `Filter ${name}, ${chosen} chosen` : `Filter ${name}`}
          trigger={
            <>
              <span>Filter</span> {chosen > 0 && <b>{chosen}</b>}
              <Chevron />
            </>
          }
        >
          <div className="ui-pop-groups">
            {fields.filter(isFilterable).map((field) => (
              <div key={field.key} role="group" aria-label={field.label}>
                <div className="ui-pop-title">{field.label}</div>
                <OptionList
                  options={optionsOf(rows, fields, view, field.key)}
                  chosen={view.filters[field.key] ?? []}
                  single={field.time !== undefined}
                  onChange={(values) => setFilters(withFilter(view, field.key, values).filters)}
                />
              </div>
            ))}
          </div>
        </Popover>
        {chosen > 0 && (
          <button type="button" className="ui-filter-clear" aria-label={`Clear the filter of ${name}`} onClick={() => setFilters({})}>
            <Cross />
          </button>
        )}
      </span>
      <span className={cx('ui-filter', main && choice?.sort && 'ui-filter-on')}>
        <Popover
          title={`Sort ${name}`}
          label={`Sort ${name}: ${choice?.sort ? sortText(fields, choice.sort) : 'same as main'}`}
          trigger={
            <>
              <span>Sort:</span> <b>{choice?.sort ? sortText(fields, choice.sort) : 'same as main'}</b>
              <Chevron />
            </>
          }
        >
          <SortChoices fields={fields} sort={view.sort} onChange={(sort) => change({ filters: view.filters, sort })} />
          {main && choice?.sort && (
            <button type="button" className="ui-filterbar-reset" onClick={() => change({ filters: view.filters })}>
              Use the main sort
            </button>
          )}
        </Popover>
      </span>
    </div>
  )
}
