// Whether the run may start now as far as its change windows go, and when the next window opens.
import type { ChangeWindowStatus } from '../../api/types'
import { Note } from '../../ui'
import { exactTime, relativeTime } from '../../ui/time'
import './changewindow.css'

export function ChangeWindowNote({ status }: { status?: ChangeWindowStatus | null }) {
  if (!status?.governed) return null
  const names = status.windows.map((window) => window.name).join(', ')
  const next = status.next_opens_at
  const byEmergencyStart = status.open_by_emergency_start === true
  const sentence = byEmergencyStart
    ? `Outside the change window (${names}). A confirmed emergency start lets the run go ahead.`
    : status.open
      ? `Inside the change window (${names}).`
      : next
        ? `Outside the change window (${names}). The run waits in the queue until the next window opens ${exactTime(next)} (${relativeTime(next)}).`
        : `Outside the change window (${names}). No window opens in the next 7 days.`
  return (
    <Note tone={status.open && !byEmergencyStart ? 'info' : 'warning'}>
      <p>{sentence}</p>
      {status.windows
        .filter((window) => window.description)
        .map((window) => (
          <small key={window.id} className="change-window-description">
            {window.description}
          </small>
        ))}
    </Note>
  )
}
