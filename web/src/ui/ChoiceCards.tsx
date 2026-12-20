import { cx } from './classnames'
import './ChoiceCards.css'

export interface ChoiceOption {
  value: string
  title: string
  description?: string
}

export interface ChoiceCardsProps {
  label: string
  options: ChoiceOption[]
  value: string
  onChange: (value: string) => void
  className?: string
}

export function ChoiceCards({ label, options, value, onChange, className }: ChoiceCardsProps) {
  return (
    <div role="group" aria-label={label} className={cx('ui-choices', className)}>
      {options.map((option) => (
        <button
          key={option.value}
          type="button"
          aria-pressed={option.value === value}
          className="ui-choice"
          onClick={() => onChange(option.value)}
        >
          <span className="ui-choice-title">{option.title}</span>
          {option.description && <span className="ui-choice-desc">{option.description}</span>}
        </button>
      ))}
    </div>
  )
}
