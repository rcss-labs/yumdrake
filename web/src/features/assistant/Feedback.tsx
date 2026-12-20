import { useEffect, useRef, useState } from 'react'
import { useRateAnswer } from './conversationQueries'
import { AssistantIcon } from './icons'
import { S } from './strings'

export interface FeedbackProps {
  /** The ledger row of the answer; an answer stored before ratings existed has none and cannot be rated. */
  requestId?: string
  /** The answer text, which Copy puts on the clipboard. */
  text: string
  /** The model, units and time line. */
  detail: string
}

/** The end of an answer: helpful, not helpful, copy, and what the answer cost. */
export function Feedback({ requestId, text, detail }: FeedbackProps) {
  const rate = useRateAnswer(requestId)
  const [rating, setRating] = useState<1 | -1 | null>(null)
  const [copied, setCopied] = useState(false)
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  useEffect(() => () => clearTimeout(timer.current), [])

  function choose(value: 1 | -1) {
    const next = rating === value ? null : value
    const before = rating
    setRating(next)
    rate.mutate(next, { onError: () => setRating(before) })
  }

  function copy() {
    void navigator.clipboard.writeText(text).then(() => {
      setCopied(true)
      clearTimeout(timer.current)
      timer.current = setTimeout(() => setCopied(false), 2000)
    })
  }

  return (
    <div className="msg-feedback">
      {requestId && (
        <>
          <button type="button" className="msg-icon-btn" aria-label={S.helpful} aria-pressed={rating === 1} onClick={() => choose(1)}>
            <AssistantIcon name="thumbUp" size={15} />
          </button>
          <button type="button" className="msg-icon-btn" aria-label={S.notHelpful} aria-pressed={rating === -1} onClick={() => choose(-1)}>
            <AssistantIcon name="thumbDown" size={15} />
          </button>
        </>
      )}
      <button type="button" className="msg-icon-btn" aria-label={S.copy} onClick={copy}>
        <AssistantIcon name="copy" size={15} />
      </button>
      <span className="msg-feedback-copied" aria-live="polite">
        {copied ? S.copied : ''}
      </span>
      {detail && <span className="msg-feedback-detail">{detail}</span>}
    </div>
  )
}
