import { cx } from './classnames'
import './StackedBar.css'

export interface StackedBarSegment {
  key: string
  label: string
  value: number
  /** A CSS colour, normally a token: `var(--accent-2)`. */
  color: string
}

export interface StackedBarProps {
  segments: StackedBarSegment[]
  /** Names the bar. Without it the bar is decorative and hidden from assistive tech: list the values in text beside it. */
  label?: string
  className?: string
}

export function StackedBar({ segments, label, className }: StackedBarProps) {
  const a11y = label ? { role: 'img', 'aria-label': label } : { 'aria-hidden': true as const }
  return (
    <div className={cx('ui-stacked', className)} {...a11y}>
      {segments
        .filter((segment) => segment.value > 0)
        .map((segment) => (
          <div
            key={segment.key}
            className="ui-stacked-seg"
            title={`${segment.label}: ${segment.value}`}
            style={{ flexGrow: segment.value, background: segment.color }}
          />
        ))}
    </div>
  )
}
