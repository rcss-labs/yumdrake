import { useQueryClient } from '@tanstack/react-query'
import { useCallback, useEffect, useRef, useState } from 'react'
import type { AssistantChatRequest } from '../../api/types'
import { emptyConversation, reduce, type ConversationAction, type ConversationState } from './conversation'
import { fetchConversation } from './conversationQueries'
import { assistantKeys } from './queries'
import { AssistantRequestError, streamChat } from './stream'
import { S } from './strings'

export interface ConversationApi extends ConversationState {
  send(request: AssistantChatRequest): void
  stop(): void
  load(id: string): Promise<void>
  reset(): void
}

/** The sentence shown to the person when the server refuses a chat request. */
function refusalMessage(error: AssistantRequestError): string {
  if (error.code === 'too_many_requests') {
    return S.tooManyTurns
  }
  if (error.code === 'assistant_feature_off') {
    return S.featureOffNotice
  }
  return error.message || S.streamLost
}

export function useConversation(): ConversationApi {
  const queryClient = useQueryClient()
  // The ref is the source of truth so send/stop read the latest state without waiting for a render.
  const stateRef = useRef<ConversationState>(emptyConversation)
  const [state, setState] = useState<ConversationState>(emptyConversation)
  const controllerRef = useRef<AbortController | null>(null)

  const dispatch = useCallback((action: ConversationAction) => {
    stateRef.current = reduce(stateRef.current, action)
    setState(stateRef.current)
  }, [])

  const refreshUse = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: assistantKeys.status })
    void queryClient.invalidateQueries({ queryKey: assistantKeys.conversations })
  }, [queryClient])

  const send = useCallback(
    (request: AssistantChatRequest) => {
      if (stateRef.current.busy) {
        return
      }
      const controller = new AbortController()
      controllerRef.current = controller
      const conversationId = stateRef.current.conversationId
      dispatch({ type: 'ask', message: request.message, at: Date.now() })
      const body = conversationId ? { ...request, conversation_id: conversationId } : request
      streamChat(body, {
        signal: controller.signal,
        onEvent: (event) => {
          if (controllerRef.current !== controller) {
            return
          }
          dispatch({ type: 'event', event, at: Date.now() })
          if (event.type === 'done') {
            refreshUse()
          }
        },
      }).catch((caught: unknown) => {
        if (controllerRef.current !== controller || controller.signal.aborted) {
          return
        }
        const error =
          caught instanceof AssistantRequestError
            ? { code: caught.code, message: refusalMessage(caught) }
            : { code: 'stream_lost', message: S.streamLost }
        dispatch({ type: 'failed', error })
      })
    },
    [dispatch, refreshUse],
  )

  const stop = useCallback(() => {
    const controller = controllerRef.current
    if (!controller || !stateRef.current.busy) {
      return
    }
    controller.abort()
    dispatch({ type: 'event', event: { type: 'done', reason: 'stopped' }, at: Date.now() })
    refreshUse()
  }, [dispatch, refreshUse])

  const abortRunning = useCallback(() => {
    controllerRef.current?.abort()
    controllerRef.current = null
  }, [])

  const load = useCallback(
    async (id: string) => {
      abortRunning()
      const conversation = await fetchConversation(id)
      dispatch({ type: 'loaded', conversation })
    },
    [abortRunning, dispatch],
  )

  const reset = useCallback(() => {
    abortRunning()
    dispatch({ type: 'reset' })
  }, [abortRunning, dispatch])

  useEffect(() => abortRunning, [abortRunning])

  return { ...state, send, stop, load, reset }
}
