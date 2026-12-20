import { cx } from './classnames'
import './Sparkline.css'

export interface SparklineProps {
  values: number[]
  /** Names the line. Without it the line is decorative and hidden from assistive tech: put the numbers in text beside it. */
  label?: string
  /** Height of the line's own box in pixels; the width fills the container. */
  height?: number
  className?: string
}

const width = 120
const pad = 2

export function Sparkline({ values, label, height = 24, className }: SparklineProps) {
  const max = Math.max(...values, 0)
  const min = Math.min(...values, 0)
  const span = max - min || 1
  const step = values.length > 1 ? width / (values.length - 1) : 0
  const points = values
    .map((v, i) => `${(i * step).toFixed(1)},${(height - pad - ((v - min) / span) * (height - pad * 2)).toFixed(1)}`)
    .join(' ')
  const a11y = label ? { role: 'img', 'aria-label': label } : { 'aria-hidden': true as const }
  return (
    <svg
      className={cx('ui-spark', className)}
      viewBox={`0 0 ${width} ${height}`}
      width="100%"
      height={height}
      preserveAspectRatio="none"
      {...a11y}
    >
      {values.length > 0 && <polyline points={points} vectorEffect="non-scaling-stroke" />}
    </svg>
  )
}
