import { useEffect, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import type { AssistantCitation, AssistantStatus } from '../../api/types'
import { Meter, Note } from '../../ui'
import { useAssistant, useFeatureOn, describePage } from './context'
import { ActionCard } from './ActionCard'
import { AnswerText } from './AnswerText'
import { Composer } from './Composer'
import { Conversations } from './Conversations'
import { Feedback } from './Feedback'
import { CitationChip, ErrorNote, RiskNote, Trace, docHref } from './MessageParts'
import { AssistantIcon, type AssistantIconName } from './icons'
import { useAssistantPanel } from './panelContext'
import type { AssistantTurn } from './conversation'
import { resetClock, resetDate, resetIn } from './resetTime'
import { S } from './strings'
import { answerDetail } from './traceLabels'
import './assistant.css'

function citationPath(citation: AssistantCitation, pageRunId: number | undefined): string | null {
  switch (citation.kind) {
    case 'log':
    case 'config':
      return citation.run_id !== undefined && citation.run_id !== pageRunId ? `/runs/${citation.run_id}` : null
    case 'doc':
      return docHref(citation) ?? null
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
      <Trace tools={turn.tools} streaming={turn.streaming && turn.text === ''} />
      {turn.text && <AnswerText text={turn.text} citations={turn.citations} onCite={onCite} />}
      {turn.streaming && <span className="assistant-caret" aria-hidden="true" />}
      {turn.citations.length > 0 && (
        <div className="assistant-sources">
          {turn.citations.map((citation) => (
            <CitationChip key={citation.n} citation={citation} onOpen={onCite} />
          ))}
        </div>
      )}
      {turn.cards.map((card) => (
        <ActionCard key={card.id} card={card} risk={turn.risk?.level} />
      ))}
      {turn.error && <ErrorNote code={turn.error.code} message={turn.error.message} provider={turn.error.provider} />}
      {!turn.streaming && turn.text !== '' && (
        <Feedback requestId={turn.requestId} text={turn.text} detail={answerDetail(turn.meta?.model ?? turn.model, turn.units, turn.seconds)} />
      )}
    </div>
  )
}

const taskIcons: Record<string, { icon: AssistantIconName; tone: string }> = {
  explain_failure: { icon: 'alert', tone: 'bad' },
  explain_sync: { icon: 'alert', tone: 'bad' },
  explain_stuck: { icon: 'pulse', tone: 'wait' },
  plan_summary: { icon: 'shield', tone: 'wait' },
  explain_job: { icon: 'spark', tone: 'run' },
  what_changed: { icon: 'pulse', tone: 'wait' },
  check_deploy: { icon: 'pulse', tone: 'run' },
}
const askIcons: { icon: AssistantIconName; tone: string }[] = [
  { icon: 'users', tone: 'run' },
  { icon: 'pulse', tone: 'neutral' },
  { icon: 'spark', tone: 'neutral' },
]

/** What stops the person asking now, and how to say it: the day's allowance or the month's budget. */
function limitOf(status: AssistantStatus | undefined): { title: string; body: string; back: string } | null {
  if (!status) return null
  if (status.month_exhausted) {
    const date = status.month_resets_at ? resetDate(status.month_resets_at) : ''
    return { title: S.limitMonthTitle, body: date ? S.limitMonth(date) : S.limitMonthNoDate, back: date ? S.backOn(date) : '' }
  }
  if (status.day_cap > 0 && status.day_used >= status.day_cap) {
    const clock = status.day_resets_at ? resetClock(status.day_resets_at) : ''
    return {
      title: S.limitDayTitle,
      body: clock ? S.limitDay(clock, resetIn(status.day_resets_at, Date.now())) : S.limitDayNoTime,
      back: clock ? S.backAt(clock) : '',
    }
  }
  return null
}

/** The docked column. Draws nothing unless the assistant is visible and open; it is not a modal, the page stays usable. */
export function AssistantPanel() {
  const panel = useAssistantPanel()
  const { setFocus } = useAssistant()
  const featureOn = useFeatureOn()
  const navigate = useNavigate()
  const composerRef = useRef<HTMLTextAreaElement>(null)
  const panelRef = useRef<HTMLElement>(null)
  const bodyRef = useRef<HTMLDivElement>(null)
  const [view, setView] = useState<'chat' | 'history'>('chat')
  const isOpen = panel?.isOpen ?? false
  const focusTick = panel?.focusTick ?? 0
  const turnCount = panel?.conversation.turns.length ?? 0
  const lastTextLength = panel?.conversation.turns[turnCount - 1]?.text.length ?? 0

  useEffect(() => {
    if (isOpen) {
      composerRef.current?.focus()
    }
  }, [isOpen, focusTick])

  // The newest words stay in view while an answer streams.
  useEffect(() => {
    const body = bodyRef.current
    if (body && view === 'chat') body.scrollTop = body.scrollHeight
  }, [turnCount, lastTextLength, view])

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
  const { status, page, pageLabel, conversation } = panel
  const limit = limitOf(status)
  const askOn = featureOn('ask')
  const suggestions = S.suggestions[page.page].filter((suggestion) => featureOn(suggestion.task))
  const inHistory = view === 'history'
  const started = conversation.turns.length > 0

  function onCite(citation: AssistantCitation) {
    setFocus(citation)
    const path = citationPath(citation, page.run_id)
    if (path) {
      navigate(path)
    }
  }

  function ask(message: string) {
    setView('chat')
    panel?.ask(message)
  }

  function openStored(id: string) {
    setView('chat')
    panel?.openStored(id)
  }

  function startNew() {
    conversation.reset()
    setView('chat')
  }

  const placeholder = limit?.back || (started ? S.followUpPlaceholder : S.composerPlaceholder)

  return (
    <aside className="ask-panel" aria-label={S.panelTitle} data-ask-panel="" ref={panelRef}>
      <header className="ask-head">
        <span className="assistant-badge" aria-hidden="true">
          <AssistantIcon name="spark" size={14} strokeWidth={2.2} />
        </span>
        <h2>{inHistory ? S.historyTitle : S.panelTitle}</h2>
        <button type="button" className="assistant-icon-btn" aria-label={S.historyLabel} aria-pressed={inHistory} onClick={() => setView(inHistory ? 'chat' : 'history')}>
          <AssistantIcon name="history" size={18} />
        </button>
        <button type="button" className="assistant-icon-btn" aria-label={S.newConversation} onClick={startNew}>
          <AssistantIcon name="plus" size={18} />
        </button>
        <button type="button" className="assistant-icon-btn" aria-label={S.close} onClick={panel.close}>
          <AssistantIcon name="close" size={18} />
        </button>
      </header>
      <div className="assistant-body" ref={bodyRef}>
        {!inHistory && page.page !== 'other' && (
          <div className="assistant-context">
            <AssistantIcon name="link" size={14} />
            <span>
              {S.contextLooking} <b>{describePage(page)}</b>
            </span>
            {pageLabel && <span className="assistant-context-label">{` · ${pageLabel}`}</span>}
          </div>
        )}
        {inHistory ? (
          <Conversations variant="history" onOpen={openStored} activeId={conversation.conversationId} />
        ) : started ? (
          <div className="assistant-turns" aria-live="polite">
            {conversation.turns.map((turn) => (
              <Turn key={turn.key} turn={turn} onCite={onCite} />
            ))}
          </div>
        ) : (
          <div className="assistant-start">
            <div>
              <h3 className="assistant-start-title">{S.startTitle[page.page]}</h3>
              <p className="assistant-sub">{S.startNote}</p>
            </div>
            <ul className="assistant-suggestions">
              {suggestions.map((suggestion, index) => {
                const look = taskIcons[suggestion.task] ?? askIcons[index % askIcons.length] ?? askIcons[0]!
                return (
                  <li key={suggestion.label}>
                    <button type="button" disabled={limit !== null} onClick={() => ask(suggestion.label)}>
                      <span className="assistant-suggestion-icon" data-tone={look.tone} aria-hidden="true">
                        <AssistantIcon name={look.icon} size={14} />
                      </span>
                      <span className="assistant-suggestion-text">
                        <span className="assistant-suggestion-label">{suggestion.label}</span>
                        <span className="assistant-sub">{suggestion.note}</span>
                      </span>
                      <AssistantIcon name="chevronRight" />
                    </button>
                  </li>
                )
              })}
            </ul>
            <Conversations variant="recent" onOpen={openStored} activeId={conversation.conversationId} />
          </div>
        )}
      </div>
      <div className="assistant-foot">
        {limit && (
          <div className="assistant-limit" role="status">
            <AssistantIcon name="clock" size={18} />
            <div>
              <p className="assistant-limit-title">{limit.title}</p>
              <p className="assistant-limit-body">{limit.body}</p>
            </div>
          </div>
        )}
        {askOn ? (
          <Composer busy={conversation.busy} disabled={limit !== null} placeholder={placeholder} inputRef={composerRef} onSend={ask} onStop={conversation.stop} />
        ) : (
          <Note>{S.askOff}</Note>
        )}
        <div className="assistant-meta">
          <span className="assistant-readonly">
            <AssistantIcon name="shield" size={13} />
            {S.footer}
          </span>
          {status && (
            <span className="assistant-use">
              <Meter className="assistant-meter" label={S.unitsMeter} value={status.day_used} max={status.day_cap} />
              <span className="assistant-num">{S.unitsToday(status.day_used, status.day_cap)}</span>
            </span>
          )}
        </div>
      </div>
    </aside>
  )
}
