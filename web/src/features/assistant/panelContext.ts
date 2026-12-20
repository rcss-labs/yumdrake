import { createContext, useContext } from 'react'
import type { AssistantPageContext, AssistantStatus } from '../../api/types'
import type { ConversationApi } from './useConversation'

/** What the provider hands the panel; the pages only ever see AssistantApi from context.ts. */
export interface AssistantPanelApi {
  isOpen: boolean
  /** Bumped on every open() so an already open panel pulls focus to its composer again. */
  focusTick: number
  status: AssistantStatus | undefined
  page: AssistantPageContext
  /** What the context chip adds after the page, such as the job's name; undefined when the page gave none. */
  pageLabel: string | undefined
  conversation: ConversationApi
  close(): void
  /** Sends a typed or suggested question as task ask from the page the person is on. */
  ask(message: string): void
  openStored(id: string): void
}

export const AssistantPanelContext = createContext<AssistantPanelApi | null>(null)

export function useAssistantPanel(): AssistantPanelApi | null {
  return useContext(AssistantPanelContext)
}
