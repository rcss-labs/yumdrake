import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import type { AssistantCitation, AssistantPageContext } from '../../api/types'
import { AssistantContext, type AssistantApi, type AssistantOpenRequest } from './context'
import { AssistantPanelContext, type AssistantPanelApi } from './panelContext'
import { useAssistantStatus } from './queries'
import { S } from './strings'
import { useConversation } from './useConversation'

const otherPage: AssistantPageContext = { page: 'other' }

function sameTarget(a: AssistantPageContext | null, b: AssistantPageContext): boolean {
  return a !== null && a.run_id === b.run_id && a.job_id === b.job_id && a.service === b.service && (b.service === undefined || a.environment === b.environment)
}

/** Supplies AssistantContext to the app and the state the panel draws. Without a visible assistant it adds nothing. */
export function AssistantProvider({ children }: { children: ReactNode }) {
  const { data: status } = useAssistantStatus()
  const visible = Boolean(status?.available && status.enabled && status.may_use)
  const conversation = useConversation()
  const conversationRef = useRef(conversation)
  useEffect(() => {
    conversationRef.current = conversation
  }, [conversation])

  const [page, setPageState] = useState<AssistantPageContext>(otherPage)
  const [pageLabel, setPageLabel] = useState<string | undefined>(undefined)
  const pageRef = useRef(page)
  const labelRef = useRef<string | undefined>(undefined)
  const [isOpen, setIsOpen] = useState(false)
  const [focusTick, setFocusTick] = useState(0)
  const [focus, setFocus] = useState<AssistantCitation | null>(null)
  const openerRef = useRef<HTMLElement | null>(null)
  // The run or job the running conversation is about, to tell when a task concerns another one.
  const conversationTargetRef = useRef<AssistantPageContext | null>(null)

  const setPage = useCallback((context: AssistantPageContext, label?: string) => {
    pageRef.current = context
    labelRef.current = label
    setPageState(context)
    setPageLabel(label)
  }, [])

  const open = useCallback(
    (request: AssistantOpenRequest) => {
      const active = document.activeElement
      if (active instanceof HTMLElement && !active.closest('[data-assistant-panel]')) {
        openerRef.current = active
      }
      const context = request.context.page === 'other' ? pageRef.current : request.context
      // The label belongs to the page the person is on; opening for another target drops it.
      setPage(context, sameTarget(pageRef.current, context) && pageRef.current.page === context.page ? labelRef.current : undefined)
      setIsOpen(true)
      setFocusTick((tick) => tick + 1)
      const message = request.task === 'ask' ? request.message : (request.message ?? S.openingMessage[request.task])
      if (!message) {
        return
      }
      const current = conversationRef.current
      if (current.turns.length > 0 && !sameTarget(conversationTargetRef.current, context)) {
        current.reset()
      }
      conversationTargetRef.current = context
      current.send({ task: request.task, message, context })
    },
    [setPage],
  )

  const close = useCallback(() => {
    setIsOpen(false)
    const opener = openerRef.current
    openerRef.current = null
    if (opener?.isConnected) {
      opener.focus()
    }
  }, [])

  const ask = useCallback((message: string) => {
    conversationTargetRef.current = pageRef.current
    conversationRef.current.send({ task: 'ask', message, context: pageRef.current })
  }, [])

  const openStored = useCallback((id: string) => {
    conversationTargetRef.current = null
    void conversationRef.current.load(id)
  }, [])

  const api = useMemo<AssistantApi>(
    () => ({ status, visible, open, setPage, focus, setFocus }),
    [status, visible, open, setPage, focus],
  )
  const panel = useMemo<AssistantPanelApi>(
    () => ({ isOpen, focusTick, status, page, pageLabel, conversation, close, ask, openStored }),
    [isOpen, focusTick, status, page, pageLabel, conversation, close, ask, openStored],
  )

  return (
    <AssistantContext.Provider value={api}>
      <AssistantPanelContext.Provider value={visible ? panel : null}>{children}</AssistantPanelContext.Provider>
    </AssistantContext.Provider>
  )
}
