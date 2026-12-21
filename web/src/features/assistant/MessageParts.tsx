import { useId, useState } from 'react'
import type { AssistantCitation, AssistantToolStatus } from '../../api/types'
import { Note } from '../../ui/Note'
import { cx } from '../../ui/classnames'
import { AssistantIcon } from './icons'
import { S } from './strings'
import { traceStepLabel, traceSummary } from './traceLabels'
import './message-parts.css'

const statusWords: Record<Exclude<AssistantToolStatus, 'ok'>, string> = {
  denied: S.toolDenied,
  policy: S.toolPolicy,
  error: S.toolError,
}

function stepTime(ms: number): string {
  return `${(ms / 1000).toFixed(1)} s`
}

export interface TraceProps {
  tools: { name: string; args: string; status: AssistantToolStatus; ms?: number }[]
  streaming: boolean
}

/** "What it read": one line saying how much was read, which opens to every step. Draws nothing for an answer that read nothing. */
export function Trace({ tools, streaming }: TraceProps) {
  const [open, setOpen] = useState(false)
  const listId = useId()
  if (tools.length === 0 && !streaming) return null
  return (
    <div className="msg-trace">
      <button type="button" className="msg-trace-toggle" aria-expanded={open} aria-controls={listId} onClick={() => setOpen((was) => !was)}>
        {streaming ? <span className="msg-trace-pulse" aria-hidden="true" /> : <AssistantIcon name="check" size={14} strokeWidth={2.4} />}
        <span>{traceSummary(tools, streaming)}</span>
        {tools.length > 0 && <AssistantIcon name={open ? 'chevronUp' : 'chevronDown'} size={12} />}
      </button>
      {open && tools.length > 0 && (
        <ul id={listId} className="msg-trace-steps">
          {tools.map((tool, index) => (
            <li key={index} className="msg-trace-step" data-status={tool.status}>
              <span className="msg-trace-dot" aria-hidden="true" />
              <span className="msg-trace-label">{traceStepLabel(tool)}</span>
              {tool.status !== 'ok' ? (
                <span className="msg-trace-note msg-trace-status">{statusWords[tool.status]}</span>
              ) : (
                tool.ms !== undefined && <span className="msg-trace-note">{stepTime(tool.ms)}</span>
              )}
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

export function citationLabel(citation: AssistantCitation): string {
  switch (citation.kind) {
    case 'log':
      return `log · leg ${citation.leg_id} · line ${citation.seq}`
    case 'config':
      return `${citation.service} · ${citation.file} · ${citation.key}`
    case 'doc':
      return `${citation.guide} · ${citation.heading}`
    case 'run':
      return `run #${citation.run_id}`
    case 'audit':
      return `audit #${citation.audit_id}`
    case 'job':
      return `job #${citation.job_id}`
  }
}

// The handle of a doc citation is doc:<guide>#<heading-id>; the part after # is the anchor.
export function docHref(citation: AssistantCitation): string | undefined {
  if (!citation.guide) return undefined
  const anchorStart = citation.handle.indexOf('#')
  const anchor = anchorStart === -1 ? '' : citation.handle.slice(anchorStart)
  return `/how-to/${encodeURIComponent(citation.guide)}${anchor}`
}

export function CitationChip({
  citation,
  onOpen,
}: {
  citation: AssistantCitation
  onOpen(citation: AssistantCitation): void
}) {
  const [showQuote, setShowQuote] = useState(false)
  const label = citationLabel(citation)
  const href = citation.kind === 'doc' ? docHref(citation) : undefined
  const content = (
    <>
      [{citation.n}]
      {showQuote && <span className="msg-chip-quote" role="tooltip">{citation.quote}</span>}
    </>
  )
  const quoteEvents = {
    onMouseEnter: () => setShowQuote(true),
    onMouseLeave: () => setShowQuote(false),
    onFocus: () => setShowQuote(true),
    onBlur: () => setShowQuote(false),
  }
  if (href) {
    return (
      <a
        className="msg-chip"
        href={href}
        title={label}
        aria-label={`Citation ${citation.n}`}
        onClick={(event) => {
          // A plain click goes through the router so the conversation stays; modified clicks keep the browser's behaviour.
          if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
          event.preventDefault()
          onOpen(citation)
        }}
        {...quoteEvents}
      >
        {content}
      </a>
    )
  }
  return (
    <button
      type="button"
      className="msg-chip"
      title={label}
      aria-label={`Citation ${citation.n}`}
      onClick={() => onOpen(citation)}
      {...quoteEvents}
    >
      {content}
    </button>
  )
}

export function RiskNote({ level, note }: { level: 'low' | 'medium' | 'high'; note: string }) {
  return (
    <div role="note" className={cx('msg-risk', level)}>
      <strong>{S.riskLevel[level]}</strong> {note}
    </div>
  )
}

export function ErrorNote({ code, message, provider }: { code: string; message: string; provider?: string }) {
  // A feature an admin turned off is not a fault: a plain notice, not an alert.
  return <Note tone={code === 'assistant_feature_off' ? 'info' : 'error'}>{provider ? `${message} (${provider})` : message}</Note>
}
