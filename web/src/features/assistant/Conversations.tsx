import { describePage } from './context'
import { Time } from '../../ui'
import { useConversations, useDeleteConversation } from './conversationQueries'
import { AssistantIcon } from './icons'
import { S } from './strings'

export interface ConversationsProps {
  /** recent: the three newest, on the start state. history: all of them, with delete. */
  variant: 'recent' | 'history'
  onOpen(id: string): void
  activeId: string | null
}

const RECENT_COUNT = 3

export function Conversations({ variant, onOpen, activeId }: ConversationsProps) {
  const { data: conversations, isPending } = useConversations(true)
  const remove = useDeleteConversation()

  if (variant === 'recent') {
    if (!conversations || conversations.length === 0) return null
    return (
      <section className="conv-recent">
        <h3 className="conv-heading">{S.recent}</h3>
        <ul>
          {conversations.slice(0, RECENT_COUNT).map((conversation) => (
            <li key={conversation.id}>
              <button type="button" className="conv-recent-row" aria-current={conversation.id === activeId ? 'true' : undefined} onClick={() => onOpen(conversation.id)}>
                <span className="conv-title">{conversation.title}</span>
                <Time iso={conversation.updated_at} />
              </button>
            </li>
          ))}
        </ul>
      </section>
    )
  }

  if (isPending) {
    return (
      <div className="conv-history" role="status" aria-label={S.loadingHistory}>
        {[0, 1, 2, 3].map((row) => (
          <div key={row} className="conv-skeleton" aria-hidden="true" />
        ))}
      </div>
    )
  }
  if (!conversations || conversations.length === 0) {
    return <p className="conv-note">{S.historyEmpty}</p>
  }
  return (
    <div className="conv-history">
      <ul>
        {conversations.map((conversation) => (
          <li key={conversation.id} className="conv-row">
            <button type="button" className="conv-open" aria-current={conversation.id === activeId ? 'true' : undefined} onClick={() => onOpen(conversation.id)}>
              <span className="conv-title">{conversation.title}</span>
              <span className="conv-where">
                {conversation.context ? `${describePage(conversation.context)} · ` : ''}
                <Time iso={conversation.updated_at} />
              </span>
            </button>
            <button type="button" className="msg-icon-btn" aria-label={S.deleteConversation} title={S.deleteConversation} onClick={() => remove.mutate(conversation.id)}>
              <AssistantIcon name="trash" />
            </button>
          </li>
        ))}
      </ul>
      <p className="conv-note">{S.historyNote}</p>
    </div>
  )
}
