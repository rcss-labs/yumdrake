import { describe, expect, it } from 'vitest'
import { answerDetail, modelName, traceStepLabel, traceSummary } from './traceLabels'

describe('traceStepLabel', () => {
  it('says what a known tool read, from its arguments', () => {
    expect(traceStepLabel({ name: 'get_run', args: '{"run_id":4821}' })).toBe('Read run #4821')
    expect(traceStepLabel({ name: 'get_run_log', args: '{"run_id":4821}' })).toBe('Read the log of run #4821')
    expect(traceStepLabel({ name: 'get_job', args: '{"job_id":13}' })).toBe('Read job #13')
    expect(traceStepLabel({ name: 'get_run', args: '{"run_id":"4821"}' })).toBe('Read run #4821')
    expect(traceStepLabel({ name: 'search_docs', args: '{"query":"rollback"}' })).toBe('Searched the docs')
  })

  it('falls back to the raw call for a tool it does not know, and for arguments it cannot read', () => {
    expect(traceStepLabel({ name: 'brand_new_tool', args: 'x=1' })).toBe('brand_new_tool x=1')
    expect(traceStepLabel({ name: 'get_run', args: 'not json' })).toBe('Read a run')
  })
})

describe('traceSummary', () => {
  const ok = { name: 'get_run', args: '{"run_id":1}', status: 'ok' as const }
  it('counts the sources read and those held back', () => {
    expect(traceSummary([ok, ok, ok, { ...ok, status: 'policy' }], false)).toBe('Read 3 sources · 1 hidden by policy')
    expect(traceSummary([ok], false)).toBe('Read 1 source')
    expect(traceSummary([ok, { ...ok, status: 'denied' }, { ...ok, status: 'error' }], false)).toBe('Read 1 source · 1 not allowed · 1 failed')
  })

  it('names the step in progress while the answer streams', () => {
    expect(traceSummary([ok, { name: 'get_run_log', args: '{"run_id":1}', status: 'ok' }], true)).toBe('Read the log of run #1…')
    expect(traceSummary([], true)).toBe('Thinking…')
  })
})

describe('modelName', () => {
  it('shortens a Claude model id and leaves any other as it is', () => {
    expect(modelName('claude-sonnet-5-5')).toBe('Sonnet 5.5')
    expect(modelName('global.anthropic.claude-haiku-5-5-20261201-v1:0')).toBe('Haiku 5.5')
    expect(modelName('gpt-5')).toBe('gpt-5')
  })
})

describe('answerDetail', () => {
  it('joins the model, the units and the seconds that are known', () => {
    expect(answerDetail('claude-sonnet-5-5', 18420, 12)).toBe('Sonnet 5.5 · 18,420 units · 12 s')
    expect(answerDetail('claude-sonnet-5-5', 0, undefined)).toBe('Sonnet 5.5')
    expect(answerDetail(undefined, 1200, 3)).toBe('1,200 units · 3 s')
    expect(answerDetail(undefined, 0, undefined)).toBe('')
  })
})

describe('traceStepLabel of get_run_blockers', () => {
  it('says what it read, from the run id', () => {
    expect(traceStepLabel({ name: 'get_run_blockers', args: '{"run_id":4821}' })).toBe('Checked what run #4821 is waiting for')
    expect(traceStepLabel({ name: 'get_run_blockers', args: 'not json' })).toBe('Checked what a run is waiting for')
  })
})
