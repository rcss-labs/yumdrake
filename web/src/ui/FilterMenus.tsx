import { useId, useState } from 'react'
import { cx } from './classnames'
import { firstDirection, isSortable, sortWords, type ListField, type ListOption, type ListSort } from './listView'

const LONG_LIST = 8

export function Chevron() {
  return (
    <svg className="ui-filter-icon" viewBox="0 0 24 24" aria-hidden="true">
      <path d="m6 9 6 6 6-6" />
    </svg>
  )
}

export function Cross() {
  return (
    <svg className="ui-filter-icon" viewBox="0 0 24 24" aria-hidden="true">
      <path d="M6 6l12 12M18 6 6 18" />
    </svg>
  )
}

/** The choices of one filter. `single` allows one at a time (a time span); a second click on it clears it. */
export function OptionList({ options, chosen, single, onChange }: { options: ListOption[]; chosen: string[]; single: boolean; onChange: (values: string[]) => void }) {
  const [find, setFind] = useState('')
  const needle = find.trim().toLowerCase()
  const shown = options.filter((option) => option.label.toLowerCase().includes(needle))
  const toggle = (value: string) => {
    if (chosen.includes(value)) onChange(chosen.filter((other) => other !== value))
    else onChange(single ? [value] : [...chosen, value])
  }
  return (
    <>
      {options.length >= LONG_LIST && (
        <input className="ui-pop-find" type="search" aria-label="Find a value" placeholder="Find a value" value={find} onChange={(event) => setFind(event.target.value)} />
      )}
      <div className="ui-pop-options">
        {shown.map((option) => (
          <label key={option.value} className={cx('ui-pop-option', chosen.includes(option.value) && 'ui-pop-option-on')}>
            <input type="checkbox" checked={chosen.includes(option.value)} onChange={() => toggle(option.value)} />
            <span>{option.label}</span> {option.count !== undefined && <span className="ui-pop-count num">{option.count}</span>}
          </label>
        ))}
        {shown.length === 0 && <p className="ui-pop-none">{options.length === 0 ? 'Nothing to choose from' : 'No value matches'}</p>}
      </div>
    </>
  )
}

/** The field and the direction to sort by. */
export function SortChoices<Row>({ fields, sort, onChange }: { fields: ListField<Row>[]; sort: ListSort; onChange: (sort: ListSort) => void }) {
  const group = useId()
  const sortable = fields.filter(isSortable)
  const current = sortable.find((field) => field.key === sort.key)
  const words = current && sortWords(current)
  return (
    <>
      <div className="ui-pop-options">
        {sortable.map((field) => (
          <label key={field.key} className={cx('ui-pop-option', field.key === sort.key && 'ui-pop-option-on')}>
            <input type="radio" name={group} checked={field.key === sort.key} onChange={() => onChange({ key: field.key, direction: firstDirection(field) })} />
            <span>{field.label}</span>
          </label>
        ))}
      </div>
      {words && (
        <div className="ui-seg ui-pop-directions" role="group" aria-label="Direction">
          {(firstDirection(current) === 'asc' ? (['asc', 'desc'] as const) : (['desc', 'asc'] as const)).map((direction) => (
            <button
              key={direction}
              type="button"
              aria-pressed={sort.direction === direction}
              className={cx(sort.direction === direction && 'ui-seg-on')}
              onClick={() => onChange({ key: sort.key, direction })}
            >
              {words[direction]}
            </button>
          ))}
        </div>
      )}
    </>
  )
}

/** "Started, newest first". */
export function sortText<Row>(fields: ListField<Row>[], sort: ListSort): string {
  const field = fields.find((candidate) => candidate.key === sort.key)
  if (!field) return ''
  const words = sortWords(field)[sort.direction]
  return `${field.label}, ${/^[AZ] to/.test(words) ? words : words.toLowerCase()}`
}
