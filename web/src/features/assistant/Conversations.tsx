import { Time } from '../../ui'
import { useConversations, useDeleteConversation } from './conversationQueries'
import { S } from './strings'

export interface ConversationsProps {
  onOpen(id: string): void
  activeId: string | null
}

export function Conversations({ onOpen, activeId }: ConversationsProps) {
  const { data: conversations } = useConversations(true)
  const remove = useDeleteConversation()
  if (!conversations || conversations.length === 0) return null
  return (
    <section>
      <h2>{S.recent}</h2>
      <ul>
        {conversations.map((conversation) => (
          <li key={conversation.id}>
            <button type="button" aria-current={conversation.id === activeId ? 'true' : undefined} onClick={() => onOpen(conversation.id)}>
              {conversation.title}
            </button>{' '}
            <Time iso={conversation.updated_at} />{' '}
            <button type="button" onClick={() => remove.mutate(conversation.id)}>
              {S.deleteConversation}
            </button>
          </li>
        ))}
      </ul>
    </section>
  )
}
