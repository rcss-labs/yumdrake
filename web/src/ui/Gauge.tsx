import type { ReactNode } from 'react'
import { cx } from './classnames'
import './Gauge.css'

export interface GaugeProps {
  /** Names the gauge, for example "Month budget". */
  label: string
  spent: number
  projected: number
  /** The value that counts as 100%. */
  max: number
  /** Shown in the middle under the arc. */
  children?: ReactNode
  /** Width of the gauge's own box in pixels; the box keeps its aspect ratio. */
  size?: number
  className?: string
}

const arc = 'M10 62 A50 50 0 0 1 110 62'

const percent = (value: number, max: number) =>
  max > 0 ? Math.round(Math.min(Math.max(value / max, 0), 1) * 100) : 0

export function Gauge({ label, spent, projected, max, children, size = 180, className }: GaugeProps) {
  const spentPct = percent(spent, max)
  const projectedPct = percent(projected, max)
  return (
    <div className={cx('ui-gauge', className)} style={{ width: size }}>
      <svg
        viewBox="0 0 120 70"
        width="100%"
        role="img"
        aria-label={`${label}: ${spentPct}% spent, ${projectedPct}% projected`}
      >
        <path className="ui-gauge-track" d={arc} pathLength={100} />
        <path className="ui-gauge-projected" d={arc} pathLength={100} strokeDasharray={`${projectedPct} 100`} />
        <path className="ui-gauge-spent" d={arc} pathLength={100} strokeDasharray={`${spentPct} 100`} />
      </svg>
      {children && <div className="ui-gauge-centre">{children}</div>}
    </div>
  )
}
