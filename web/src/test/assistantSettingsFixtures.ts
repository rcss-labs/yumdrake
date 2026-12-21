import type { AssistantAdminView, AssistantCatalogue, AssistantChangesView, AssistantPrices, AssistantSettings } from '../api/types'

export const storedSettings: AssistantSettings = {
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
  prices: { fast: { in: 0, out: 0 }, deep: { in: 0, out: 0 } },
  policy: { default: { send: 'bedrock_only', redact: true }, labels: {} },
  budget: { monthly_usd: 50, daily_units: 20000, turn_units: 40000 },
  features: { off: [], categories_off: [], tools_off: [] },
}

export const catalogueFixture: AssistantCatalogue = {
  features: [
    { id: 'ask', needs: [] },
    { id: 'explain_failure', needs: ['get_run', 'get_run_log'] },
    { id: 'plan_summary', needs: ['get_run', 'get_plan'] },
    { id: 'palette_ask', needs: [] },
  ],
  categories: [
    { id: 'jobs', tools: ['list_jobs', 'get_job'] },
    { id: 'runs', tools: ['list_runs', 'get_run', 'get_run_log', 'get_plan'] },
  ],
}

export const livePrices: AssistantPrices = {
  checked_at: '2026-12-20T08:00:00Z',
  fast: { model: 'anthropic.claude-haiku-5-5', in: 1, out: 5, source: 'aws_price_list', rate: 'regional', state: 'live', fetched_at: '2026-12-20T08:00:00Z', error: '' },
  deep: { model: 'anthropic.claude-sonnet-5-5', in: 3.3, out: 16.5, source: 'aws_price_list', rate: 'regional', state: 'live', fetched_at: '2026-12-20T08:00:00Z', error: '' },
}

export const storedAdminView: AssistantAdminView = {
  settings: storedSettings,
  month_used_usd: 27.1,
  env_keys: [],
  secrets_prefix: 'yumdrake/assistant/',
  labels: ['prod', 'staging'],
  prices: livePrices,
  access: {
    granted_people: 34,
    groups: [
      { group_id: 1, name: 'Platform', members: 8 },
      { group_id: 2, name: 'Backend', members: 14 },
    ],
  },
  catalogue: catalogueFixture,
}

export const changesFixture: AssistantChangesView = {
  items: [
    { at: '2026-12-20T13:42:00Z', actor: 'Pavel R.', changes: [{ field: 'models.deep', from: 'anthropic.claude-haiku-5-5', to: 'anthropic.claude-sonnet-5-5' }] },
    { at: '2026-12-03T09:00:00Z', actor: 'Pavel R.', changes: [{ field: 'budget.monthly_usd', from: '25', to: '50' }] },
  ],
}
