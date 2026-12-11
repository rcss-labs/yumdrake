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
  /** Tells the panel which page the person is on. */
  setPage(context: AssistantPageContext): void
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

/** Tells the panel which page this is for as long as the caller is mounted. */
export function useAssistantPage(context: AssistantPageContext): void {
  const { setPage } = useAssistant()
  const { page, run_id: runId, job_id: jobId, environment } = context
  useEffect(() => {
    setPage({ page, run_id: runId, job_id: jobId, environment })
    return () => setPage({ page: 'other' })
  }, [setPage, page, runId, jobId, environment])
}
