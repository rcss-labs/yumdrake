import { useSearchParams } from 'react-router-dom'
import type { AssistantOutcome, AssistantUsagePeriodKey } from '../../api/types'
import { ErrorState, Segmented, StatusPill, Tabs, type TabItem } from '../../ui'
import { useAssistantAdmin, useAssistantStatus } from '../assistant/queries'
import { AssistantActivityTab } from './AssistantActivityTab'
import { AssistantAlerts } from './AssistantAlerts'
import { AssistantOverviewTab } from './AssistantOverviewTab'
import { AssistantSettingsTab } from './AssistantSettingsTab'
import { AssistantUsageTab } from './AssistantUsageTab'
import type { OpenActivity } from './assistantTabs'
import { useAssistantUsage } from './assistantUsageQueries'
import { U } from './assistantUsageStrings'
import { providerTitle } from './settings/ProviderSection'
import { isSection, type SectionId } from './settings/sections'
import './assistant-section.css'

type TabId = 'overview' | 'usage' | 'activity' | 'settings'

const TABS: TabItem[] = [
  { id: 'overview', label: U.shell.tabOverview },
  { id: 'usage', label: U.shell.tabUsage },
  { id: 'activity', label: U.shell.tabActivity },
  { id: 'settings', label: U.shell.tabSettings },
]
const PERIODS = Object.keys(U.periods) as AssistantUsagePeriodKey[]
const OUTCOMES = Object.keys(U.outcomes) as AssistantOutcome[]

const isTab = (value: string | null): value is TabId => TABS.some((tab) => tab.id === value)
const isPeriod = (value: string | null): value is AssistantUsagePeriodKey => PERIODS.some((period) => period === value)
const isOutcome = (value: string | null): value is AssistantOutcome => OUTCOMES.some((outcome) => outcome === value)

/** The assistant page: a status line, a period and four tabs. The tab, period and Activity filters live in the URL. */
export function AssistantSection() {
  const [params, setParams] = useSearchParams()
  const status = useAssistantStatus()
  const admin = useAssistantAdmin()

  const tabParam = params.get('tab')
  const periodParam = params.get('period')
  const outcomeParam = params.get('outcome')
  const sectionParam = params.get('section')
  const tab: TabId = isTab(tabParam) ? tabParam : 'overview'
  const period: AssistantUsagePeriodKey = isPeriod(periodParam) ? periodParam : 'this_month'
  const outcome: AssistantOutcome | '' = isOutcome(outcomeParam) ? outcomeParam : ''
  const section: SectionId = isSection(sectionParam) ? sectionParam : 'provider'
  const userParam = Number(params.get('user'))
  const userId = Number.isInteger(userParam) && userParam > 0 ? userParam : 0

  const usage = useAssistantUsage(period, { enabled: tab !== 'settings' })

  /** Changes some parameters at once; '' removes one. Moves replace the history entry, as the job page's tabs do. */
  const update = (changes: Record<string, string>) =>
    setParams((current) => {
      const next = new URLSearchParams(current)
      // The People list on the Usage tab keeps its filters in the address; another tab does not inherit them.
      if ('tab' in changes) for (const key of [...next.keys()]) if (key.startsWith('people-')) next.delete(key)
      for (const [key, value] of Object.entries(changes)) {
        if (value === '') next.delete(key)
        else next.set(key, value)
      }
      return next
    }, { replace: true })

  const openActivity: OpenActivity = (filter) =>
    update({ tab: 'activity', outcome: filter.outcome ?? '', user: filter.userId ? String(filter.userId) : '' })
  const openSettings = () => update({ tab: 'settings', section: 'limits' })

  const view = status.data
  const panelId = (id: string) => `assistant-panel-${id}`

  const body = () => {
    if (tab === 'settings') return <AssistantSettingsTab section={section} onSection={(id) => update({ section: id })} />
    // Activity needs the usage answer only for its list of people, so it shows without it.
    if (tab === 'activity') {
      return (
        <AssistantActivityTab
          period={period}
          people={usage.data?.people ?? []}
          outcomes={usage.data?.outcomes}
          outcome={outcome}
          userId={userId}
          onFilterChange={(filter) => update({ outcome: filter.outcome, user: filter.userId ? String(filter.userId) : '' })}
        />
      )
    }
    if (usage.error) {
      return <ErrorState error={usage.error} onRetry={() => void usage.refetch()} />
    }
    // While the answer is loading the tabs hold the place of every card, so nothing moves when it arrives.
    const data = usage.data
    return (
      <>
        {data && <AssistantAlerts usage={data} onOpenActivity={openActivity} onOpenSettings={openSettings} />}
        {tab === 'overview' ? (
          <AssistantOverviewTab usage={data} onOpenActivity={openActivity} />
        ) : (
          <AssistantUsageTab usage={data} period={period} onOpenActivity={openActivity} onOpenSettings={openSettings} />
        )}
      </>
    )
  }

  const settings = admin.data?.settings
  const region = settings?.provider === 'bedrock' ? settings.providers.bedrock.region : ''
  const provider = settings ? [providerTitle(settings.provider), region].filter((part) => part !== '').join(' · ') : ''

  return (
    <div className="assistant-shell">
      <div className="assistant-head">
        <div className="assistant-title">
          <h2>{U.shell.title}</h2>
          {view && (
            <p className="assistant-status">
              <StatusPill status={view.enabled ? 'succeeded' : 'skipped'} label={view.enabled ? U.shell.running : U.shell.off} />
              {provider !== '' && <span>{provider}</span>}
              {view.provider !== '' && (
                <>
                  <span aria-hidden="true" className="assistant-dot">
                    ·
                  </span>
                  <span>
                    {U.shell.fast} <code className="mono">{view.models.fast}</code>
                  </span>
                  <span aria-hidden="true" className="assistant-dot">
                    ·
                  </span>
                  <span>
                    {U.shell.deep} <code className="mono">{view.models.deep}</code>
                  </span>
                </>
              )}
            </p>
          )}
        </div>
        {tab !== 'settings' && (
          <Segmented
            label={U.shell.period}
            value={period}
            onChange={(key) => update({ period: key })}
            options={PERIODS.map((key) => ({ value: key, label: U.periods[key] }))}
          />
        )}
      </div>
      <Tabs
        tabs={TABS}
        active={tab}
        label={U.shell.tabsLabel}
        panelId={panelId}
        onChange={(id) => update({ tab: id })}
      />
      <div role="tabpanel" id={panelId(tab)} className="assistant-panel">
        {body()}
      </div>
    </div>
  )
}
