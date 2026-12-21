import { describe, expect, it } from 'vitest'
import type { AssistantAdminView, AssistantSettings } from '../../api/types'
import { BEDROCK_MODELS, formProblems } from './assistantForm'
import { S } from '../assistant/strings'

const storedSettings: AssistantSettings = {
  enabled: true,
  level: 'explain',
  provider: 'bedrock',
  providers: {
    bedrock: { region: 'eu-central-1' },
    anthropic: { key_secret: '' },
    openai: { key_secret: '' },
    gemini: { key_secret: '' },
  },
  models: { fast: 'anthropic.claude-haiku-5-5', deep: 'anthropic.claude-sonnet-5-5' },
  prices: { fast: { in: 1, out: 5 }, deep: { in: 3, out: 15 } },
  policy: { default: { send: 'bedrock_only', redact: true }, labels: {} },
  budget: { monthly_usd: 0, daily_units: 1000, turn_units: 10000 },
  features: { off: [], categories_off: [], tools_off: [] },
}

const storedView: AssistantAdminView = {
  settings: storedSettings,
  month_used_usd: 0,
  env_keys: [],
  secrets_prefix: 'yumdrake/assistant/',
  labels: [],
  prices: {
    checked_at: null,
    fast: { model: '', in: 0, out: 0, source: 'none', rate: '', state: 'missing', fetched_at: null, error: '' },
    deep: { model: '', in: 0, out: 0, source: 'none', rate: '', state: 'missing', fetched_at: null, error: '' },
  },
  access: { granted_people: 0, groups: [] },
  catalogue: { features: [], categories: [] },
}

function withSettings(patch: Partial<AssistantSettings>, viewPatch: Partial<AssistantAdminView> = {}) {
  return formProblems({ ...storedSettings, ...patch }, { ...storedView, ...viewPatch })
}

describe('the Bedrock model list', () => {
  it('offers each model in the region and through the global inference profile, by their ids', () => {
    expect(BEDROCK_MODELS.map((model) => model.id)).toEqual([
      'anthropic.claude-haiku-5-5',
      'anthropic.claude-sonnet-5-5',
      'anthropic.claude-opus-5-5',
      'global.anthropic.claude-haiku-5-5',
      'global.anthropic.claude-sonnet-5-5',
      'global.anthropic.claude-opus-5-5',
    ])
  })
})

describe('formProblems', () => {
  it('finds no problem in settings the server accepts', () => {
    expect(formProblems(storedSettings, storedView)).toEqual({})
  })

  it('refuses a Bedrock model with a cross-region prefix, on that field', () => {
    expect(withSettings({ models: { fast: 'anthropic.claude-haiku-5-5', deep: 'us.anthropic.claude-sonnet-5-5' } })).toHaveProperty(
      'models-deep',
    )
  })

  it('accepts the global inference profile of a Bedrock model', () => {
    expect(withSettings({ models: { fast: 'global.anthropic.claude-haiku-5-5', deep: 'global.anthropic.claude-sonnet-5-5' } })).toEqual({})
  })

  it('a monthly cap needs no prices: the server looks them up', () => {
    const problems = withSettings({
      budget: { monthly_usd: 5, daily_units: 1000, turn_units: 10000 },
      prices: { fast: { in: 0, out: 0 }, deep: { in: 0, out: 0 } },
    })
    expect(problems).toEqual({})
  })

  it('ignores the legacy prices: they are not a setting any more', () => {
    expect(withSettings({ prices: { fast: { in: -1, out: 99999 }, deep: { in: 0, out: 0 } } })).toEqual({})
  })

  it('a key provider outside the environment needs a secret name with the secrets prefix', () => {
    const problems = withSettings({
      provider: 'anthropic',
      providers: { ...storedSettings.providers, anthropic: { key_secret: 'other/key' } },
    })
    expect(Object.keys(problems)).toEqual(['credential'])
  })

  it('a key provider whose key is in the environment needs no secret name', () => {
    const problems = withSettings(
      { provider: 'anthropic', providers: { ...storedSettings.providers, anthropic: { key_secret: '' } } },
      { env_keys: ['anthropic'] },
    )
    expect(problems).toEqual({})
  })

  it('keeps the budget numbers within the server ranges, each on its own field', () => {
    const problems = withSettings({ budget: { monthly_usd: 0, daily_units: 0, turn_units: 10000 } })
    expect(Object.keys(problems)).toEqual(['daily-units'])
  })

  it('caps the month at 1000 dollars, a day at 1000 to 1000000 units and an answer at 200000 units', () => {
    expect(withSettings({ budget: { monthly_usd: 1000, daily_units: 1000000, turn_units: 200000 } })).toEqual({})
    const problems = withSettings({ budget: { monthly_usd: 1001, daily_units: 999, turn_units: 200001 } })
    expect(problems).toEqual({
      'monthly-cap': S.admin.problems.monthlyRange,
      'daily-units': S.admin.problems.dailyRange,
      'turn-units': S.admin.problems.turnRange,
    })
    expect(withSettings({ budget: { monthly_usd: 10, daily_units: 1000001, turn_units: 60000 } })).toEqual({
      'daily-units': S.admin.problems.dailyRange,
    })
  })
})
