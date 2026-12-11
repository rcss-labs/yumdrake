import { Link } from 'react-router-dom'
import type { AssistantCitation } from '../../api/types'
import { isAppPath, parseAnswer, type AnswerInline } from './answerModel'

interface AnswerTextProps {
  text: string
  citations: AssistantCitation[]
  allowedLinks?: string[]
  onCite(citation: AssistantCitation): void
}

export function AnswerText({ text, citations, allowedLinks = [], onCite }: AnswerTextProps) {
  const renderInline = (parts: AnswerInline[]) =>
    parts.map((part, index) => {
      switch (part.kind) {
        case 'text':
          return part.text
        case 'strong':
          return <strong key={index}>{part.text}</strong>
        case 'code':
          return <code key={index}>{part.text}</code>
        case 'link':
          if (isAppPath(part.target)) {
            return (
              <Link key={index} to={part.target}>
                {part.label}
              </Link>
            )
          }
          if (allowedLinks.includes(part.target)) {
            return (
              <a key={index} href={part.target} target="_blank" rel="noopener noreferrer">
                {part.label}
              </a>
            )
          }
          return `${part.label} (${part.target})`
        case 'cite': {
          const citation = citations.find((candidate) => candidate.n === part.n)
          if (!citation) return `[${part.n}]`
          return (
            <button key={index} type="button" aria-label={`Citation ${part.n}`} onClick={() => onCite(citation)}>
              {part.n}
            </button>
          )
        }
      }
    })

  return (
    <div className="answer-text">
      {parseAnswer(text).map((node, index) => {
        if (node.kind === 'code') {
          return (
            <pre key={index}>
              <code>{node.text}</code>
            </pre>
          )
        }
        if (node.kind === 'list') {
          const Tag = node.ordered ? 'ol' : 'ul'
          return (
            <Tag key={index}>
              {node.items.map((item, itemIndex) => (
                <li key={itemIndex}>{renderInline(item)}</li>
              ))}
            </Tag>
          )
        }
        return <p key={index}>{renderInline(node.parts)}</p>
      })}
    </div>
  )
}
