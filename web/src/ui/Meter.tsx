import { cx } from './classnames'
import './Meter.css'

export interface MeterProps {
  label: string
  value: number
  max: number
  className?: string
}

export type MeterTone = 'ok' | 'warn' | 'bad'

export function meterTone(value: number, max: number): MeterTone {
  const ratio = max > 0 ? value / max : 0
  if (ratio >= 1) return 'bad'
  if (ratio >= 0.8) return 'warn'
  return 'ok'
}

export function Meter({ label, value, max, className }: MeterProps) {
  const fill = max > 0 ? Math.min(Math.max(value / max, 0), 1) * 100 : 0
  return (
    <div
      role="meter"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={max}
      aria-valuenow={value}
      data-tone={meterTone(value, max)}
      className={cx('ui-meter', className)}
    >
      <div className="ui-meter-fill" style={{ width: `${fill}%` }} />
    </div>
  )
}
