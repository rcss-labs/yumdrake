import type { AssistantOutcome, AssistantPersonRow, AssistantUsagePeriodKey, AssistantUsageView } from '../../api/types'

/** Opens the Activity tab with these filters ('' and 0 mean any). */
export type OpenActivity = (filter: { outcome?: AssistantOutcome | ''; userId?: number }) => void

/** Props of AssistantOverviewTab (AssistantOverviewTab.tsx). */
export interface OverviewTabProps {
  /** Undefined while the usage answer is loading: the tab then holds the place of every card. */
  usage: AssistantUsageView | undefined
  onOpenActivity: OpenActivity
}

/** Props of AssistantUsageTab (AssistantUsageTab.tsx). */
export interface UsageTabProps {
  /** Undefined while the usage answer is loading. */
  usage: AssistantUsageView | undefined
  period: AssistantUsagePeriodKey
  onOpenActivity: OpenActivity
  onOpenSettings: () => void
}

/** Props of AssistantActivityTab (AssistantActivityTab.tsx); outcome and userId are controlled by the shell. */
export interface ActivityTabProps {
  period: AssistantUsagePeriodKey
  people: AssistantPersonRow[]
  /** The period's answers by outcome, for the counts on the chips; undefined while the usage answer is loading. */
  outcomes?: Record<AssistantOutcome, number>
  outcome: AssistantOutcome | ''
  userId: number
  onFilterChange: (filter: { outcome: AssistantOutcome | ''; userId: number }) => void
}

/** Props of AssistantAlerts (AssistantAlerts.tsx). */
export interface AlertsProps {
  usage: AssistantUsageView
  onOpenActivity: OpenActivity
  onOpenSettings: () => void
}
