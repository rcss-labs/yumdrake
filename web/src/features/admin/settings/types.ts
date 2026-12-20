import type { AssistantAdminView, AssistantSettings, AssistantUsageView } from '../../../api/types'

/** What every section of the Settings screen is given. */
export interface SectionProps {
  /** What the server holds: prices, access, the month's use. */
  view: AssistantAdminView
  /** The form: the loaded settings with the person's edits. */
  draft: AssistantSettings
  /** Problems the form sees, keyed by field. */
  problems: Record<string, string>
  update: (change: (current: AssistantSettings) => AssistantSettings) => void
  /** This month's usage, when it could be read. */
  usage: AssistantUsageView | undefined
}
