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
  /** ms is how long the step took; only a turn watched live has it. */
  tools: { name: string; args: string; status: AssistantToolStatus; ms?: number }[]
  citations: AssistantCitation[]
  cards: AssistantCard[]
  risk?: { level: 'low' | 'medium' | 'high'; note: string }
  error?: { code: string; message: string; provider?: string }
  streaming: boolean
  meta?: { provider: string; model: string }
  /** The ledger row of the answer, which a rating is stored against. */
  requestId?: string
  /** The model of a stored answer; a live one has it in meta. */
  model?: string
  /** Tokens, in and out, the turn used. */
  units: number
  /** How long the turn took; known when it was watched to its end or stored with it. */
  seconds?: number
  /** Internal: when the turn began and when its last step ended, in the clock the events were stamped with. */
  startedAt?: number
  lastAt?: number
}

export interface ConversationState {
  conversationId: string | null
  turns: AssistantTurn[]
  busy: boolean
}

export type ConversationAction =
  /** at is the moment, in ms, the action happened; it times the steps and the turn. Tests may leave it out. */
  | { type: 'ask'; message: string; at?: number }
  | { type: 'event'; event: AssistantEvent; at?: number }
  | { type: 'failed'; error: { code: string; message: string } }
  | { type: 'loaded'; conversation: AssistantConversation }
  | { type: 'reset' }

export const emptyConversation: ConversationState = { conversationId: null, turns: [], busy: false }

function newTurn(key: string, role: AssistantTurn['role'], text: string, streaming: boolean): AssistantTurn {
  return { key, role, text, tools: [], citations: [], cards: [], streaming, units: 0 }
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

function applyEvent(state: ConversationState, event: AssistantEvent, at: number | undefined): ConversationState {
  const next = updateStreamingTurn(state, (turn) => {
    switch (event.type) {
      case 'meta':
        return { ...turn, meta: { provider: event.provider, model: event.model }, requestId: event.request_id }
      case 'text':
        return { ...turn, text: turn.text + event.delta }
      case 'tool': {
        const ms = at !== undefined && turn.lastAt !== undefined ? at - turn.lastAt : undefined
        return {
          ...turn,
          lastAt: at ?? turn.lastAt,
          tools: [...turn.tools, { name: event.name, args: event.args, status: event.status, ...(ms === undefined ? {} : { ms }) }],
        }
      }
      case 'usage':
        return { ...turn, units: turn.units + event.in + event.out }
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
        return {
          ...turn,
          streaming: false,
          ...(at !== undefined && turn.startedAt !== undefined ? { seconds: Math.round((at - turn.startedAt) / 1000) } : {}),
        }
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
          { ...newTurn(`turn-${index + 1}`, 'assistant', '', true), startedAt: action.at, lastAt: action.at },
        ],
      }
    }
    case 'event':
      return applyEvent(state, action.event, action.at)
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
          requestId: message.request_id,
          model: message.model,
          units: message.units ?? 0,
          seconds: message.seconds,
        })),
      }
    case 'reset':
      return emptyConversation
  }
}

