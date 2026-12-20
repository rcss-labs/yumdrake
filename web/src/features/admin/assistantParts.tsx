import type { ReactNode } from 'react'
import { StackedBar } from '../../ui'

/** A horizontal bar filled to `percent` of its track; decorative, put the number in text beside it. */
export function ShareBar({ percent, color = 'var(--accent)' }: { percent: number; color?: string }) {
  const filled = Math.min(100, Math.max(0, percent))
  return (
    <StackedBar
      className="ap-share"
      segments={[
        { key: 'filled', label: String(filled), value: filled, color },
        { key: 'rest', label: String(100 - filled), value: 100 - filled, color: 'transparent' },
      ]}
    />
  )
}

/** Dots standing for the people who may use the assistant; the filled ones used it. Decorative: the count is in text. */
export function SeatDots({ filled, total }: { filled: number; total: number }) {
  const shown = Math.min(Math.max(total, 0), 40)
  const lit = total > 0 ? Math.round((Math.min(filled, total) / total) * shown) : 0
  return (
    <div className="ap-seats" aria-hidden="true">
      {Array.from({ length: shown }, (_, index) => (
        <span key={index} className={index < lit ? 'ap-seat ap-seat-on' : 'ap-seat'} />
      ))}
    </div>
  )
}

/** The initials of a name in a round badge. */
export function Avatar({ name, large = false }: { name: string; large?: boolean }) {
  const initials = name
    .split(/\s+/)
    .filter((part) => part !== '')
    .slice(0, 2)
    .map((part) => part.charAt(0).toUpperCase())
    .join('')
  return (
    <span className={large ? 'ap-avatar ap-avatar-lg' : 'ap-avatar'} aria-hidden="true">
      {initials || '?'}
    </span>
  )
}

/** A card-sized grey block that holds the place of a card that is still loading. */
export function SkeletonCard({ className = '', children }: { className?: string; children?: ReactNode }) {
  return (
    <div className={`aov-skeleton-card ${className}`.trim()} aria-hidden="true">
      {children ?? (
        <>
          <span className="ap-skeleton ap-skeleton-line" />
          <span className="ap-skeleton ap-skeleton-block" />
        </>
      )}
    </div>
  )
}
