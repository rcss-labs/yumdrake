import { cx } from './classnames'
import './Switch.css'

export interface SwitchProps {
  /** Names the switch for assistive tech. */
  label: string
  checked: boolean
  onChange: (checked: boolean) => void
  disabled?: boolean
  className?: string
}

export function Switch({ label, checked, onChange, disabled, className }: SwitchProps) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      aria-label={label}
      disabled={disabled}
      className={cx('ui-switch', className)}
      onClick={() => onChange(!checked)}
    >
      <span className="ui-switch-knob" />
    </button>
  )
}
