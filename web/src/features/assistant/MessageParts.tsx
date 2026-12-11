import { useState } from 'react'
import type { AssistantCitation, AssistantToolStatus } from '../../api/types'
import { Note } from '../../ui/Note'
import { cx } from '../../ui/classnames'
import { S } from './strings'
import './message-parts.css'

const statusWords: Record<Exclude<AssistantToolStatus, 'ok'>, string> = {
  denied: S.toolDenied,
  policy: S.toolPolicy,
  error: S.toolError,
}

export function ToolLine({ name, args, status }: { name: string; args: string; status: AssistantToolStatus }) {
  return (
    <div className="msg-tool">
      <span className="msg-tool-call">{`${name} ${args}`}</span>
      {status !== 'ok' && <span className="msg-tool-status">{statusWords[status]}</span>}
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

export function ErrorNote({ message, provider }: { code: string; message: string; provider?: string }) {
  return <Note tone="error">{provider ? `${message} (${provider})` : message}</Note>
}
