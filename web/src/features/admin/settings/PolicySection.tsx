import { useMemo } from 'react'
import { Card } from '../../../ui'
import { useInventory } from '../../inventory/queries'
import { S } from '../../assistant/strings'
import { AssistantPolicyTable } from '../AssistantPolicyTable'
import type { SectionProps } from './types'

export function PolicySection({ view, draft, update }: SectionProps) {
  const inventory = useInventory()
  const environments = useMemo(() => {
    const byLabel: Record<string, string[]> = {}
    for (const environment of inventory.data?.environments ?? []) {
      if (environment.label !== '') (byLabel[environment.label] ??= []).push(environment.name)
    }
    return byLabel
  }, [inventory.data])

  return (
    <Card flush className="settings-card settings-card-flush">
      <div className="settings-card-head">
        <h2 className="settings-h2">{S.settings.policyTitle}</h2>
        <p className="settings-sub">{S.settings.policyNote}</p>
      </div>
      <div className="settings-scroll">
        <AssistantPolicyTable
          labels={view.labels}
          policy={draft.policy}
          provider={draft.provider}
          environments={environments}
          onChange={(policy) => update((current) => ({ ...current, policy }))}
        />
      </div>
      <dl className="settings-legend">
        {S.settings.policyLegend.map(([term, meaning]) => (
          <div key={term}>
            <dt>{term}</dt>
            <dd>{meaning}</dd>
          </div>
        ))}
      </dl>
    </Card>
  )
}
