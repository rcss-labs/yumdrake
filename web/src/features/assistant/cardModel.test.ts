import { describe, expect, it } from 'vitest'
import type { AssistantCard } from '../../api/types'
import { CARD_HEADER, cardAction, cardTitle, cancelApplies, rerunApplies } from './cardModel'

const card = (kind: AssistantCard['kind'], extra: Partial<AssistantCard> = {}): AssistantCard => ({ id: 'c1', kind, params: {}, reason: '', ...extra })

describe('cardAction', () => {
  it.each([
    ['run', 'run'],
    ['rerun_failed', 'run'],
    ['cancel', 'cancel'],
  ] as const)('%s needs %s', (kind, action) => {
    expect(cardAction(kind)).toBe(action)
  })
})

describe('cardTitle', () => {
  it.each([
    [card('rerun_failed', { run_id: 4812 }), undefined, 'Re-run the failed services of run #4812'],
    [card('cancel', { run_id: 4812 }), undefined, 'Cancel run #4812'],
    [card('run', { job_id: 3, params: { environment: 'prod' } }), 'Billing service only', 'Run Billing service only in prod'],
    [card('run', { job_id: 3, params: { environment: 'prod' } }), undefined, 'Run #3 in prod'],
  ])('%j', (value, jobName, title) => {
    expect(cardTitle(value, jobName)).toBe(title)
  })
})

describe('whether the action still applies', () => {
  it('a re-run needs a final run that did not fully succeed', () => {
    expect(rerunApplies('failed')).toBe(true)
    expect(rerunApplies('partially_succeeded')).toBe(true)
    expect(rerunApplies('cancelled')).toBe(true)
    expect(rerunApplies('succeeded')).toBe(false)
    expect(rerunApplies('running')).toBe(false)
  })
  it('a cancel needs a run that has not finished', () => {
    expect(cancelApplies('running')).toBe(true)
    expect(cancelApplies('waiting_approval')).toBe(true)
    expect(cancelApplies('succeeded')).toBe(false)
    expect(cancelApplies('cancelling')).toBe(false)
  })
  it('names the header', () => {
    expect(CARD_HEADER).toBe('X-Yumdrake-Assistant-Card')
  })
})
