import type { AssistantAdminView, AssistantSettings } from '../../api/types'
import { S } from '../assistant/strings'

/**
 * The Bedrock models the form suggests: each in the region, and through Bedrock's global inference profile,
 * which may serve a call from any commercial region. Current Claude models are offered on Bedrock only
 * through inference profiles, so the in-region ids work only where a region still serves them on demand.
 */
export const BEDROCK_MODELS: { id: string; label: string }[] = [
  { id: 'anthropic.claude-haiku-5-5', label: 'Claude Haiku 5.5' },
  { id: 'anthropic.claude-sonnet-5-5', label: 'Claude Sonnet 5.5' },
  { id: 'anthropic.claude-opus-5-5', label: 'Claude Opus 5.5' },
  { id: 'global.anthropic.claude-haiku-5-5', label: 'Claude Haiku 5.5 (global)' },
  { id: 'global.anthropic.claude-sonnet-5-5', label: 'Claude Sonnet 5.5 (global)' },
  { id: 'global.anthropic.claude-opus-5-5', label: 'Claude Opus 5.5 (global)' },
]

const KEY_PROVIDERS = ['anthropic', 'openai', 'gemini'] as const
type KeyProvider = (typeof KEY_PROVIDERS)[number]

const isKeyProvider = (provider: string): provider is KeyProvider => (KEY_PROVIDERS as readonly string[]).includes(provider)

/** Problems the form can see, keyed by the id of the field they belong to. Mirrors the server's checks (O8). */
export function formProblems(settings: AssistantSettings, view: AssistantAdminView): Record<string, string> {
  const problems: Record<string, string> = {}
  const bedrock = settings.provider === 'bedrock'

  for (const slot of ['fast', 'deep'] as const) {
    const model = settings.models[slot]
    if (model.trim() === '') {
      problems[`models-${slot}`] = S.admin.problems.modelRequired
    } else if (/\s/.test(model) || model.length > 200) {
      problems[`models-${slot}`] = S.admin.problems.modelFormat
    } else if (bedrock && !model.replace(/^global\./, '').startsWith('anthropic.')) {
      problems[`models-${slot}`] = S.admin.problems.bedrockModel
    }
    for (const direction of ['in', 'out'] as const) {
      const price = settings.prices[slot][direction]
      if (!(price >= 0 && price <= 10000)) {
        problems[`price-${slot}-${direction}`] = S.admin.problems.price
      }
    }
  }

  const { monthly_usd: monthly, daily_units: daily, turn_units: turn } = settings.budget
  const pricesSet = (['fast', 'deep'] as const).every(
    (slot) => settings.prices[slot].in > 0 && settings.prices[slot].out > 0,
  )
  if (!(monthly >= 0 && monthly <= 1000)) {
    problems['monthly-cap'] = S.admin.problems.monthlyRange
  } else if (monthly > 0 && !pricesSet) {
    problems['monthly-cap'] = S.admin.problems.capNeedsPrices
  }
  if (!(daily >= 1000 && daily <= 1000000)) {
    problems['daily-units'] = S.admin.problems.dailyRange
  }
  if (!(turn >= 1000 && turn <= 200000)) {
    problems['turn-units'] = S.admin.problems.turnRange
  }

  const provider = settings.provider
  if (isKeyProvider(provider) && !view.env_keys.includes(provider)) {
    const secret = settings.providers[provider].key_secret
    if (secret === '') {
      problems.credential = S.admin.problems.secretRequired
    } else if (!secret.startsWith(view.secrets_prefix)) {
      problems.credential = S.admin.problems.secretPrefix(view.secrets_prefix)
    }
  }

  return problems
}
