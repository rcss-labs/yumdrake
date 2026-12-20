import type { AssistantActivityView, AssistantSubjectUsageView, AssistantUsageDay, AssistantUsageView } from '../api/types'

const spent = [2.1, 3.4, 4.0, 4.6, 1.2, 0.6, 4.9, 5.3, 4.8, 5.2, 5.7]

/** Dec 1–11 of this month's sample, the day's spend as in the design mockup. */
export const usageDaysFixture: AssistantUsageDay[] = spent.map((cost, index) => ({
  day: `2026-12-${String(index + 1).padStart(2, '0')}`,
  answers: Math.round(cost / 0.033),
  units: Math.round((cost / 0.033) * 11900),
  cost_usd: cost,
}))

/** A month with three people and two groups; every list has rows. */
export const assistantUsageFixture: AssistantUsageView = {
  period: { key: 'this_month', from: '2026-12-01', to: '2026-12-31' },
  monthly_cap_usd: 150,
  daily_limit_units: 200000,
  projected_usd: 117.8,
  totals: {
    answers: 1268,
    finished: 1171,
    cost_usd: 41.8,
    units_in: 13_800_000,
    units_out: 1_400_000,
    active_people: 3,
    granted_people: 5,
    cost_per_answer_usd: 0.033,
    units_per_answer: 11900,
    median_seconds: 6.4,
    p90_seconds: 18,
    max_units_answer: 31_200,
  },
  outcomes: { open: 0, done: 1171, error: 38, cancelled: 31, budget: 19, timeout: 9 },
  days: usageDaysFixture,
  tasks: [
    { task: 'explain_failure', answers: 312, cost_usd: 22.4 },
    { task: 'ask', answers: 744, cost_usd: 13.1 },
    { task: 'explain_job', answers: 128, cost_usd: 4.3 },
    { task: 'plan_summary', answers: 84, cost_usd: 2.0 },
  ],
  models: [
    { slot: 'deep', model: 'anthropic.claude-sonnet-5-5', answers: 440, cost_usd: 35.5, units_in: 11_200_000, units_out: 1_100_000 },
    { slot: 'fast', model: 'anthropic.claude-haiku-5-5', answers: 828, cost_usd: 6.3, units_in: 2_600_000, units_out: 300_000 },
  ],
  cards: [
    { kind: 'run', suggested: 96, opened: 70, used: 41 },
    { kind: 'rerun_failed', suggested: 84, opened: 60, used: 38 },
    { kind: 'cancel', suggested: 32, opened: 15, used: 8 },
  ],
  reads: { total: 4912, logs: 2140, runs: 1806, definitions: 966, other: 0 },
  people: [
    { user_id: 11, name: 'Dana Levi', email: 'dana@example.com', groups: ['On-call', 'Platform'], answers: 600, cost_usd: 20.1, units_today: 148000, limit_hits: 6, last_at: '2026-12-11T10:41:00Z' },
    { user_id: 12, name: 'Noa Ben-David', email: 'noa@example.com', groups: ['On-call', 'Payments'], answers: 476, cost_usd: 15.9, units_today: 200000, limit_hits: 13, last_at: '2026-12-11T10:20:00Z' },
    { user_id: 13, name: 'Maya Cohen', email: 'maya@example.com', groups: ['Web'], answers: 192, cost_usd: 5.8, units_today: 22000, limit_hits: 0, last_at: '2026-12-10T15:02:00Z' },
  ],
  groups: [
    { group_id: 21, name: 'On-call', members: 3, active: 2, answers: 1076, cost_usd: 36.0, limit_hits: 19, top_task: 'explain_failure' },
    { group_id: 22, name: 'Web', members: 2, active: 1, answers: 192, cost_usd: 5.8, limit_hits: 0, top_task: 'ask' },
  ],
  alerts: [
    { kind: 'error_burst', severity: 'error', day: '2026-12-09', count: 21 },
    { kind: 'limit_reached', severity: 'warning', user_id: 12, name: 'Noa Ben-David', count: 9 },
  ],
  estimate: {
    total_usd: 42,
    slots: [
      { slot: 'fast', answers: 460, usd: 6.4 },
      { slot: 'deep', answers: 186, usd: 35.6 },
    ],
  },
}

/** An empty period as the server answers it: no answers or people, but every group that has members is still listed. */
export const emptyUsageFixture: AssistantUsageView = {
  ...assistantUsageFixture,
  period: { key: 'last_month', from: '2026-11-01', to: '2026-11-30' },
  projected_usd: null,
  totals: { ...assistantUsageFixture.totals, answers: 0, finished: 0, cost_usd: 0, units_in: 0, units_out: 0, active_people: 0, cost_per_answer_usd: 0, units_per_answer: 0, median_seconds: 0, p90_seconds: 0, max_units_answer: 0 },
  outcomes: { open: 0, done: 0, error: 0, cancelled: 0, budget: 0, timeout: 0 },
  days: [],
  tasks: [],
  models: [],
  cards: [
    { kind: 'run', suggested: 0, opened: 0, used: 0 },
    { kind: 'rerun_failed', suggested: 0, opened: 0, used: 0 },
    { kind: 'cancel', suggested: 0, opened: 0, used: 0 },
  ],
  reads: { total: 0, logs: 0, runs: 0, definitions: 0, other: 0 },
  people: [],
  groups: [
    { group_id: 21, name: 'On-call', members: 3, active: 0, answers: 0, cost_usd: 0, limit_hits: 0, top_task: '' },
    { group_id: 22, name: 'Web', members: 2, active: 0, answers: 0, cost_usd: 0, limit_hits: 0, top_task: '' },
  ],
  alerts: [],
}

export const personUsageFixture: AssistantSubjectUsageView = {
  period: assistantUsageFixture.period,
  days: usageDaysFixture.map((day, index) => ({ ...day, units: index === 10 ? 200000 : 90000 })),
  tasks: [
    { task: 'explain_failure', answers: 340, cost_usd: 12.0 },
    { task: 'ask', answers: 136, cost_usd: 3.9 },
  ],
}

export const groupUsageFixture: AssistantSubjectUsageView = {
  ...personUsageFixture,
  member_costs: assistantUsageFixture.people.slice(0, 2),
}

export const activityFixture: AssistantActivityView = {
  items: [
    { request_id: 'r1', user_id: 11, name: 'Dana Levi', started_at: '2026-12-11T10:41:00Z', ended_at: '2026-12-11T10:41:14Z', task: 'explain_failure', provider: 'anthropic', model: 'claude-sonnet-5-5', run_id: 4812, reads: 14, units: 38200, cost_usd: 0.11, outcome: 'done', card_used: 'rerun_failed' },
    { request_id: 'r2', user_id: 12, name: 'Noa Ben-David', started_at: '2026-12-11T10:20:00Z', ended_at: '2026-12-11T10:20:00Z', task: 'explain_failure', provider: 'anthropic', model: 'claude-sonnet-5-5', run_id: 2210, reads: 0, units: 0, cost_usd: 0, outcome: 'budget', card_used: '' },
    { request_id: 'r3', user_id: 13, name: 'Maya Cohen', started_at: '2026-12-10T15:02:00Z', ended_at: null, task: 'ask', provider: 'anthropic', model: 'claude-haiku-5-5', reads: 2, units: 4800, cost_usd: 0.01, outcome: 'open', card_used: '' },
  ],
  next: 'cursor-2',
}
