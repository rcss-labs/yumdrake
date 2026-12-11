import { Button, Note } from '../../ui'
import type { AssistantAlert } from '../../api/types'
import type { AlertsProps } from './assistantTabs'
import { U } from './assistantUsageStrings'

const dollars = (amount: number) => `$${amount.toFixed(2)}`

/** "2026-12-09" as "Dec 9"; the day is a calendar date, so no time zone is applied. */
function dayLabel(day: string): string {
  const [year, month, date] = day.split('-').map(Number)
  return new Date(Date.UTC(year ?? 1970, (month ?? 1) - 1, date ?? 1)).toLocaleDateString(undefined, {
    month: 'short',
    day: 'numeric',
    timeZone: 'UTC',
  })
}

export function AssistantAlerts({ usage, onOpenActivity, onOpenSettings }: AlertsProps) {
  if (usage.alerts.length === 0) {
    return null
  }

  const row = (alert: AssistantAlert) => {
    switch (alert.kind) {
      case 'over_pace':
        return {
          text: U.alerts.overPace(dollars(alert.projected_usd ?? 0), dollars(usage.monthly_cap_usd)),
          action: U.alerts.changeLimits,
          run: onOpenSettings,
        }
      case 'error_burst':
        return {
          text: U.alerts.errorBurst(alert.count ?? 0, dayLabel(alert.day ?? '')),
          action: U.alerts.seeAnswers,
          run: () => onOpenActivity({ outcome: 'error' }),
        }
      case 'limit_reached':
        return {
          text: U.alerts.limitReached(alert.name ?? '', alert.count ?? 0),
          action: U.alerts.changeLimits,
          run: onOpenSettings,
        }
    }
  }

  return (
    <section className="assistant-alerts" aria-label={U.alerts.label}>
      {usage.alerts.map((alert) => {
        const { text, action, run } = row(alert)
        return (
          <Note
            key={`${alert.kind}-${alert.user_id ?? alert.day ?? ''}`}
            tone={alert.severity}
            className="assistant-alert"
          >
            <span>{text}</span>
            <Button size="sm" onClick={run}>
              {action}
            </Button>
          </Note>
        )
      })}
    </section>
  )
}
