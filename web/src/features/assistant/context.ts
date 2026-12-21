import { createContext, useContext, useEffect } from 'react'
import type { AssistantCitation, AssistantPageContext, AssistantStatus, AssistantTask } from '../../api/types'

export interface AssistantOpenRequest {
  task: AssistantTask
  context: AssistantPageContext
  message?: string
}

export interface AssistantApi {
  /** What the server says about the assistant; undefined until it has answered. */
  status: AssistantStatus | undefined
  /** Whether the assistant is drawn at all (available, enabled and the person may use it). */
  visible: boolean
  /** Opens the panel for a task from the page the person is on. */
  open(request: AssistantOpenRequest): void
  /** Tells the panel which page the person is on; label is what the context chip adds after the page, kept in the browser. */
  setPage(context: AssistantPageContext, label?: string): void
  /** The citation a page should show (a log line, a config key), or null. */
  focus: AssistantCitation | null
  setFocus(citation: AssistantCitation | null): void
}

const unavailable: AssistantApi = {
  status: undefined,
  visible: false,
  open: () => {},
  setPage: () => {},
  focus: null,
  setFocus: () => {},
}

/** The default is "no assistant": every page may use it without a provider. */
export const AssistantContext = createContext<AssistantApi>(unavailable)

export function useAssistant(): AssistantApi {
  return useContext(AssistantContext)
}

/** Whether an administrator left a feature (a chat task, or "palette_ask") on; true until the server says it is off or stopped. */
export function useFeatureOn(): (task: string) => boolean {
  const { status } = useAssistant()
  const off = status?.features_off
  return (task) => !(off ?? []).includes(task)
}

/** Tells the panel which page this is for as long as the caller is mounted. The label (a job's name, say) is for the context chip only and never goes to the server. */
export function useAssistantPage(context: AssistantPageContext, label?: string): void {
  const { setPage } = useAssistant()
  const { page, run_id: runId, job_id: jobId, environment, service } = context
  useEffect(() => {
    const target = { page, run_id: runId, job_id: jobId, environment, service }
    if (label === undefined) setPage(target)
    else setPage(target, label)
    return () => setPage({ page: 'other' })
  }, [setPage, page, runId, jobId, environment, service, label])
}

/** What the page is, in the words of the context chip and the history: "Run #4821", "Inventory". */
export function describePage(context: AssistantPageContext): string {
  switch (context.page) {
    case 'run':
      return context.run_id === undefined ? 'Run' : `Run #${context.run_id}`
    case 'job':
      return context.job_id === undefined ? 'Job' : `Job #${context.job_id}`
    case 'approval':
      return context.run_id === undefined ? 'Approvals' : `Approval #${context.run_id}`
    case 'inventory':
      return 'Inventory'
    case 'service':
      return context.service === undefined ? 'Service' : `Service ${context.service}`
    case 'overview':
      return 'Overview'
    case 'queue':
      return 'Queue'
    case 'other':
      return 'Yumdrake'
  }
}
