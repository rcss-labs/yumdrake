import { cx } from './classnames'
import './Donut.css'

export interface DonutSegment {
  key: string
  label: string
  value: number
  /** A CSS colour, normally a token: `var(--ok)`. */
  color: string
  /** Makes the legend row a button. */
  onSelect?: () => void
}

export interface DonutProps {
  segments: DonutSegment[]
  /** Names the chart. */
  label: string
  formatValue?: (value: number) => string
  /** Side of the chart's own box in pixels. */
  size?: number
  className?: string
}

const radius = 40
const circumference = 2 * Math.PI * radius
const gap = 1.2

export function Donut({ segments, label, formatValue = (v) => String(v), size = 136, className }: DonutProps) {
  const total = segments.reduce((sum, s) => sum + Math.max(s.value, 0), 0)
  const lengths = segments.map((s) => (total > 0 ? (Math.max(s.value, 0) / total) * circumference : 0))
  const arcs = segments.map((segment, i) => ({
    segment,
    length: lengths[i] ?? 0,
    offset: lengths.slice(0, i).reduce((sum, l) => sum + l, 0),
  }))
  const summary = segments.map((s) => `${s.label} ${formatValue(s.value)}`).join(', ')
  return (
    <div className={cx('ui-donut', className)}>
      <svg
        className="ui-donut-chart"
        viewBox="0 0 100 100"
        width={size}
        height={size}
        role="img"
        aria-label={`${label}: ${summary}`}
      >
        <circle className="ui-donut-track" cx="50" cy="50" r={radius} />
        {total === 0 && <circle className="ui-donut-empty" cx="50" cy="50" r={radius} />}
        {arcs
          .filter((arc) => arc.length > 0)
          .map(({ segment, length, offset: start }) => (
            <circle
              key={segment.key}
              className="ui-donut-seg"
              cx="50"
              cy="50"
              r={radius}
              stroke={segment.color}
              strokeDasharray={`${Math.max(length - gap, 0.1)} ${circumference}`}
              strokeDashoffset={-start}
              transform="rotate(-90 50 50)"
            />
          ))}
      </svg>
      <ul className="ui-donut-legend">
        {segments.map((segment) => {
          const content = (
            <>
              <span className="ui-donut-dot" style={{ background: segment.color }} aria-hidden="true" />
              <span className="ui-donut-name">{segment.label}</span>
              <span className="ui-donut-value num">{formatValue(segment.value)}</span>
            </>
          )
          return (
            <li key={segment.key}>
              {segment.onSelect ? (
                <button type="button" className="ui-donut-row ui-donut-row-button" onClick={segment.onSelect}>
                  {content}
                </button>
              ) : (
                <div className="ui-donut-row">{content}</div>
              )}
            </li>
          )
        })}
      </ul>
    </div>
  )
}
