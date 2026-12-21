import { useCallback, useEffect, useRef, useState } from 'react'
import type { AssistantCitation } from '../../api/types'
import { S } from '../assistant/strings'
import { AssistantRequestError, streamChat } from '../assistant/stream'

export type PlanSummaryState = 'idle' | 'loading' | 'done' | 'error'

export interface PlanSummary {
  state: PlanSummaryState
  risk?: { level: 'low' | 'medium' | 'high'; note: string }
  text: string
  citations: AssistantCitation[]
  error?: string
  start(): void
}

/** Asks the assistant to summarise one run's plan. Nothing is requested until start() is called; unmounting aborts it. */
export function usePlanSummary(runId: number): PlanSummary {
  const [state, setState] = useState<PlanSummaryState>('idle')
  const [risk, setRisk] = useState<PlanSummary['risk']>()
  const [text, setText] = useState('')
  const [citations, setCitations] = useState<AssistantCitation[]>([])
  const [error, setError] = useState<string>()
  const controller = useRef<AbortController | null>(null)

  useEffect(() => () => controller.current?.abort(), [])

  const start = useCallback(() => {
    controller.current?.abort()
    const next = new AbortController()
    controller.current = next
    setState('loading')
    setRisk(undefined)
    setText('')
    setCitations([])
    setError(undefined)
    streamChat(
      { task: 'plan_summary', message: S.openingMessage.plan_summary, context: { page: 'run', run_id: runId } },
      {
        signal: next.signal,
        onEvent(event) {
          switch (event.type) {
            case 'risk':
              setRisk({ level: event.level, note: event.note })
              break
            case 'text':
              setText((previous) => previous + event.delta)
              break
            case 'cite':
              setCitations((previous) => [...previous, event.citation])
              break
            case 'error':
              setError(event.message)
              setState('error')
              break
            case 'done':
              setState((current) => (current === 'error' ? current : 'done'))
              break
          }
        },
      },
    ).catch((caught: unknown) => {
      if (next.signal.aborted) return
      if (caught instanceof AssistantRequestError && caught.code === 'too_many_requests') {
        setError(S.tooManyTurns)
      } else if (caught instanceof AssistantRequestError && caught.code === 'assistant_feature_off') {
        setError(S.featureOffNotice)
      } else {
        setError(caught instanceof Error ? caught.message : String(caught))
      }
      setState('error')
    })
  }, [runId])

  return { state, risk, text, citations, error, start }
}
