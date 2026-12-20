import type { AssistantSettingChange } from '../../../api/types'
import { Card, Loading, StackedBar, Time } from '../../../ui'
import { useAssistantChanges } from '../../assistant/queries'
import { S } from '../../assistant/strings'
import { useAssistantUsage } from '../assistantUsageQueries'
import { usd } from './format'

const SLOT_TITLES = { fast: 'Fast', deep: 'Deep' } as const
const SLOT_COLORS = { fast: 'var(--accent-3)', deep: 'var(--accent)' } as const

function describe(change: AssistantSettingChange): string {
  const label = S.settings.changeFields[change.field] ?? S.settings.changeField(change.field)
  return S.settings.changeFromTo(label, change.from, change.to)
}

/** The estimate of the month's cost and the latest saves, beside the form. */
export function SettingsAside() {
  const usage = useAssistantUsage('this_month')
  const changes = useAssistantChanges()
  const estimate = usage.data?.estimate
  const items = changes.data?.items ?? []

  return (
    <aside className="settings-aside" aria-label={S.settings.asideLabel}>
      <Card className="settings-card">
        <p className="settings-label">{S.settings.estimateTitle}</p>
        {usage.isPending && <Loading />}
        {estimate && (
          <>
            <p className="settings-big">{usd(estimate.total_usd)}</p>
            <StackedBar
              segments={estimate.slots.map((slot) => ({
                key: slot.slot,
                label: SLOT_TITLES[slot.slot],
                value: slot.usd,
                color: SLOT_COLORS[slot.slot],
              }))}
            />
            <ul className="settings-rows">
              {estimate.slots.map((slot) => (
                <li key={slot.slot}>
                  <span>{S.settings.estimateSlot(SLOT_TITLES[slot.slot], slot.answers)}</span>
                  <span className="num">{usd(slot.usd)}</span>
                </li>
              ))}
            </ul>
            <p className="settings-sub">{S.settings.estimateNote}</p>
          </>
        )}
      </Card>
      {items.length > 0 && (
        <Card className="settings-card">
          <p className="settings-label">{S.settings.changesTitle}</p>
          <ul className="settings-changes">
            {items.map((item) => (
              <li key={item.at}>
                <div>
                  {describe(item.changes[0]!)}
                  {item.changes.length > 1 && <span className="settings-sub"> {S.settings.changeMore(item.changes.length - 1)}</span>}
                </div>
                <div className="settings-sub">
                  {item.actor} · <Time iso={item.at} />
                </div>
              </li>
            ))}
          </ul>
        </Card>
      )}
    </aside>
  )
}
