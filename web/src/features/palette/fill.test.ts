import { describe, expect, it } from 'vitest'
import type { AssistantStatus, PaletteMatch } from '../../api/types'
import { assistantStatusFixture } from '../../test/fixtures'
import { fillOffReason, looksLikeWords, matchSummary, prefillOf, runFormPath } from './fill'

const usable: AssistantStatus = { ...assistantStatusFixture, available: true, enabled: true, may_use: true, day_cap: 10, day_used: 3 }

const match: PaletteMatch = {
  job_id: 'deploy web',
  job_title: 'Deploy web',
  environment: 'qa/1',
  inputs: { ticket: 'OPS-12' },
  selection: [{ group: 'apps', version: '1.4.2', services: [] }],
  unresolved: [],
  confidence: 0.9,
}

describe('fillOffReason', () => {
  it('is null when the assistant is usable', () => {
    expect(fillOffReason(usable, true)).toBeNull()
  })
  it('says it is still loading without a status', () => {
    expect(fillOffReason(undefined, true)).toBe('the assistant is still loading')
  })
  it('says it is not set up when not available', () => {
    expect(fillOffReason({ ...usable, available: false }, true)).toBe('the assistant is not set up')
  })
  it('says it is switched off', () => {
    expect(fillOffReason({ ...usable, enabled: false }, true)).toBe('the assistant is switched off')
  })
  it('says there is no access when the person may not use it or it is hidden', () => {
    expect(fillOffReason({ ...usable, may_use: false }, true)).toBe('you have no access to the assistant')
    expect(fillOffReason(usable, false)).toBe('you have no access to the assistant')
  })
  it('says an admin turned it off when palette_ask is in features_off', () => {
    expect(fillOffReason({ ...usable, features_off: ['palette_ask'] }, true)).toBe('an admin turned it off')
  })
  it('says the month budget is used up', () => {
    expect(fillOffReason({ ...usable, month_exhausted: true }, true)).toBe("the assistant's monthly budget is used up")
  })
  it('says the day allowance is used, but not when there is no cap', () => {
    expect(fillOffReason({ ...usable, day_used: 10 }, true)).toBe("you have used today's assistant allowance")
    expect(fillOffReason({ ...usable, day_cap: 0, day_used: 50 }, true)).toBeNull()
  })
})

describe('looksLikeWords', () => {
  it('needs two or more words', () => {
    expect(looksLikeWords('deploy')).toBe(false)
    expect(looksLikeWords('  deploy  ')).toBe(false)
    expect(looksLikeWords('deploy web')).toBe(true)
  })
  it('is false for a run number', () => {
    expect(looksLikeWords('#42')).toBe(false)
    expect(looksLikeWords('# 42')).toBe(false)
  })
})

describe('runFormPath and prefillOf', () => {
  it('encodes the job and environment', () => {
    expect(runFormPath(match)).toBe('/jobs/deploy%20web?tab=run&env=qa%2F1')
  })
  it('carries the words and what was read', () => {
    expect(prefillOf(match, 'deploy web')).toEqual({ text: 'deploy web', inputs: match.inputs, selection: match.selection, unresolved: [] })
  })
})

describe('matchSummary', () => {
  it('lists environment, versions and inputs', () => {
    expect(matchSummary({ ...match, environment: 'qa' })).toBe('qa · apps 1.4.2 · ticket OPS-12')
  })
  it('says how many were not filled', () => {
    const unresolved = [
      { field: 'input x', value: '1', reason: 'bad' },
      { field: 'input y', value: '2', reason: 'bad' },
    ]
    expect(matchSummary({ ...match, environment: 'qa', unresolved })).toBe('qa · apps 1.4.2 · ticket OPS-12 · 2 not filled')
  })
})
