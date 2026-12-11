import type {
  AssistantCard,
  AssistantCitation,
  AssistantConversation,
  AssistantEvent,
  AssistantToolStatus,
} from '../../api/types'

export interface AssistantTurn {
  key: string
  role: 'user' | 'assistant'
  text: string
  tools: { name: string; args: string; status: AssistantToolStatus }[]
  citations: AssistantCitation[]
  cards: AssistantCard[]
  risk?: { level: 'low' | 'medium' | 'high'; note: string }
  error?: { code: string; message: string; provider?: string }
  streaming: boolean
  meta?: { provider: string; model: string }
}

export interface ConversationState {
  conversationId: string | null
  turns: AssistantTurn[]
  busy: boolean
}

export type ConversationAction =
  | { type: 'ask'; message: string }
  | { type: 'event'; event: AssistantEvent }
  | { type: 'failed'; error: { code: string; message: string } }
  | { type: 'loaded'; conversation: AssistantConversation }
  | { type: 'reset' }

export const emptyConversation: ConversationState = { conversationId: null, turns: [], busy: false }

function newTurn(key: string, role: AssistantTurn['role'], text: string, streaming: boolean): AssistantTurn {
  return { key, role, text, tools: [], citations: [], cards: [], streaming }
}

function riskLevel(level: string): 'low' | 'medium' | 'high' {
  return level === 'medium' || level === 'high' ? level : 'low'
}

/** Applies a change to the last turn when it is an assistant turn still streaming; otherwise the state is returned unchanged. */
function updateStreamingTurn(state: ConversationState, change: (turn: AssistantTurn) => AssistantTurn): ConversationState {
  const last = state.turns[state.turns.length - 1]
  if (!last || last.role !== 'assistant' || !last.streaming) {
    return state
  }
  return { ...state, turns: [...state.turns.slice(0, -1), change(last)] }
}

function applyEvent(state: ConversationState, event: AssistantEvent): ConversationState {
  const next = updateStreamingTurn(state, (turn) => {
    switch (event.type) {
      case 'meta':
        return { ...turn, meta: { provider: event.provider, model: event.model } }
      case 'text':
        return { ...turn, text: turn.text + event.delta }
      case 'tool':
        return { ...turn, tools: [...turn.tools, { name: event.name, args: event.args, status: event.status }] }
      case 'cite':
        return {
          ...turn,
          citations: [...turn.citations.filter((citation) => citation.n !== event.citation.n), event.citation],
        }
      case 'card':
        return { ...turn, cards: [...turn.cards, event.card] }
      case 'risk':
        return { ...turn, risk: { level: event.level, note: event.note } }
      case 'error':
        return { ...turn, error: { code: event.code, message: event.message, provider: event.provider } }
      case 'done':
        return { ...turn, streaming: false }
      default:
        return turn
    }
  })
  if (next === state) {
    return state
  }
  if (event.type === 'meta') {
    return { ...next, conversationId: event.conversation_id }
  }
  if (event.type === 'done') {
    return { ...next, busy: false }
  }
  return next
}

export function reduce(state: ConversationState, action: ConversationAction): ConversationState {
  switch (action.type) {
    case 'ask': {
      const index = state.turns.length
      return {
        ...state,
        busy: true,
        turns: [
          ...state.turns,
          newTurn(`turn-${index}`, 'user', action.message, false),
          newTurn(`turn-${index + 1}`, 'assistant', '', true),
        ],
      }
    }
    case 'event':
      return applyEvent(state, action.event)
    case 'failed': {
      const next = updateStreamingTurn(state, (turn) => ({ ...turn, streaming: false, error: action.error }))
      return { ...next, busy: false }
    }
    case 'loaded':
      return {
        conversationId: action.conversation.id,
        busy: false,
        turns: action.conversation.messages.map((message, index) => ({
          ...newTurn(`turn-${index}`, message.role, message.text, false),
          tools: message.tools,
          citations: message.citations,
          cards: message.cards,
          risk: message.risk ? { level: riskLevel(message.risk.level), note: message.risk.note } : undefined,
        })),
      }
    case 'reset':
      return emptyConversation
  }
}

