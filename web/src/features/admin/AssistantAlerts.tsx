import { Button, Note } from '../../ui'
import type { AssistantAlert } from '../../api/types'
import { dayLabels, money } from './assistantFormat'
import type { AlertsProps } from './assistantTabs'
import { U } from './assistantUsageStrings'

export function AssistantAlerts({ usage, onOpenActivity, onOpenSettings }: AlertsProps) {
  if (usage.alerts.length === 0) {
    return null
  }

  const row = (alert: AssistantAlert) => {
    switch (alert.kind) {
      case 'over_pace':
        return {
          text: U.alerts.overPace(money(alert.projected_usd ?? 0), money(usage.monthly_cap_usd)),
          action: U.alerts.changeLimits,
          run: onOpenSettings,
        }
      case 'error_burst':
        return {
          text: U.alerts.errorBurst(alert.count ?? 0, dayLabels(alert.day ?? '').label),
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
