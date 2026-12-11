import { useEffect, useRef } from 'react'
import { useNavigate } from 'react-router-dom'
import type { AssistantCitation } from '../../api/types'
import { useAssistant } from './context'
import { ActionCard } from './ActionCard'
import { AnswerText } from './AnswerText'
import { Composer } from './Composer'
import { Conversations } from './Conversations'
import { CitationChip, ErrorNote, RiskNote, ToolLine } from './MessageParts'
import { useAssistantPanel } from './panelContext'
import type { AssistantTurn } from './conversation'
import { S } from './strings'
import './assistant.css'

/** The first day of next month, UTC, the way the budget sentence names it. */
function monthResetDate(): string {
  const now = new Date()
  return new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth() + 1, 1)).toLocaleDateString('en-US', {
    month: 'long',
    day: 'numeric',
    timeZone: 'UTC',
  })
}

function citationPath(citation: AssistantCitation, pageRunId: number | undefined): string | null {
  switch (citation.kind) {
    case 'log':
    case 'config':
      return citation.run_id !== undefined && citation.run_id !== pageRunId ? `/runs/${citation.run_id}` : null
    case 'doc': {
      const anchorStart = citation.handle.indexOf('#')
      return citation.guide ? `/how-to/${citation.guide}${anchorStart === -1 ? '' : citation.handle.slice(anchorStart)}` : null
    }
    case 'run':
      return citation.run_id !== undefined ? `/runs/${citation.run_id}` : null
    case 'job':
      return citation.job_id !== undefined ? `/jobs/${citation.job_id}` : null
    case 'audit':
      return null
  }
}

function Turn({ turn, onCite }: { turn: AssistantTurn; onCite(citation: AssistantCitation): void }) {
  if (turn.role === 'user') {
    return <p className="assistant-user">{turn.text}</p>
  }
  return (
    <div className="assistant-answer">
      {turn.risk && <RiskNote level={turn.risk.level} note={turn.risk.note} />}
      {turn.tools.map((tool, index) => (
        <ToolLine key={index} name={tool.name} args={tool.args} status={tool.status} />
      ))}
      {turn.text && <AnswerText text={turn.text} citations={turn.citations} onCite={onCite} />}
      {turn.citations.length > 0 && (
        <div className="assistant-sources">
          {turn.citations.map((citation) => (
            <CitationChip key={citation.n} citation={citation} onOpen={onCite} />
          ))}
        </div>
      )}
      {turn.cards.map((card) => (
        <ActionCard key={card.id} card={card} />
      ))}
      {turn.error && <ErrorNote code={turn.error.code} message={turn.error.message} provider={turn.error.provider} />}
    </div>
  )
}

/** The docked column. Draws nothing unless the assistant is visible and open; it is not a modal, the page stays usable. */
export function AssistantPanel() {
  const panel = useAssistantPanel()
  const { setFocus } = useAssistant()
  const navigate = useNavigate()
  const composerRef = useRef<HTMLTextAreaElement>(null)
  const panelRef = useRef<HTMLElement>(null)
  const isOpen = panel?.isOpen ?? false
  const focusTick = panel?.focusTick ?? 0

  useEffect(() => {
    if (isOpen) {
      composerRef.current?.focus()
    }
  }, [isOpen, focusTick])

  const close = panel?.close
  useEffect(() => {
    const element = panelRef.current
    if (!isOpen || !element || !close) return
    function onKeyDown(event: globalThis.KeyboardEvent) {
      if (event.key === 'Escape') {
        event.stopPropagation()
        close?.()
      }
    }
    element.addEventListener('keydown', onKeyDown)
    return () => element.removeEventListener('keydown', onKeyDown)
  }, [isOpen, close])

  if (!panel || !panel.isOpen) {
    return null
  }
  const { status, page, conversation } = panel
  const lastMeta = [...conversation.turns].reverse().find((turn) => turn.meta)?.meta
  const provider = lastMeta?.provider ?? status?.provider ?? ''
  const model = lastMeta?.model ?? status?.models.fast ?? ''
  const exhausted = status?.month_exhausted ?? false

  function onCite(citation: AssistantCitation) {
    setFocus(citation)
    const path = citationPath(citation, page.run_id)
    if (path) {
      navigate(path)
    }
  }

  return (
    <aside className="assistant-panel" aria-label={S.panelTitle} data-assistant-panel="" ref={panelRef}>
      <header className="assistant-head">
        <div>
          <h2>{S.panelTitle}</h2>
          <span className="assistant-model">{[provider, model].filter(Boolean).join(' · ')}</span>
        </div>
        <button type="button" onClick={panel.close}>
          {S.close}
        </button>
      </header>
      <p className="assistant-footer">{S.footer}</p>
      <div className="assistant-body">
        {conversation.turns.length === 0 ? (
          <>
            <ul className="assistant-suggestions">
              {S.suggestions[page.page].map((suggestion) => (
                <li key={suggestion.label}>
                  <button type="button" disabled={exhausted} onClick={() => panel.ask(suggestion.label)}>
                    {suggestion.label}
                  </button>
                </li>
              ))}
            </ul>
            <Conversations onOpen={panel.openStored} activeId={conversation.conversationId} />
          </>
        ) : (
          <>
            <button type="button" className="assistant-new" onClick={conversation.reset}>
              {S.newConversation}
            </button>
            <div className="assistant-turns" aria-live="polite">
              {conversation.turns.map((turn) => (
                <Turn key={turn.key} turn={turn} onCite={onCite} />
              ))}
            </div>
          </>
        )}
      </div>
      <div className="assistant-foot">
        {exhausted && <p role="status">{S.budgetMonth(monthResetDate())}</p>}
        <Composer
          busy={conversation.busy}
          disabled={exhausted}
          inputRef={composerRef}
          onSend={panel.ask}
          onStop={conversation.stop}
        />
        {status && <p className="assistant-use">{S.unitsToday(status.day_used, status.day_cap)}</p>}
      </div>
    </aside>
  )
}
