import { useCallback } from 'react'
import { useAssistant, useFeatureOn } from './context'
import { S } from './strings'

/** The sidebar button that opens the assistant with a plain question; drawn only when the assistant is visible. */
export function AskButton() {
  const { visible, open } = useAssistant()
  const featureOn = useFeatureOn()
  const ask = useCallback(() => open({ task: 'ask', context: { page: 'other' } }), [open])
  if (!visible || !featureOn('ask')) return null
  return (
    <button type="button" className="shell-ask" onClick={ask}>
      <span>{S.ask}</span>
    </button>
  )
}
