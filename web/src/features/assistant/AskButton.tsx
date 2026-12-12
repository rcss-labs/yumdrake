import { useCallback } from 'react'
import { useAssistant } from './context'
import { isMacPlatform, useCommandK } from '../../shell/useCommandK'
import { S } from './strings'

/** The sidebar button that opens the assistant with a plain question; drawn only when the assistant is visible. */
export function AskButton() {
  const { visible, open } = useAssistant()
  const ask = useCallback(() => open({ task: 'ask', context: { page: 'other' } }), [open])
  useCommandK(visible, ask)
  if (!visible) return null
  const hint = isMacPlatform() ? S.shortcutMac : S.shortcutOther
  return (
    <button type="button" className="shell-ask" onClick={ask}>
      <span>{S.ask}</span>
      <kbd>{hint}</kbd>
    </button>
  )
}
