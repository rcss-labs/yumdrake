import { describe, expect, it } from 'vitest'
import type { JobGroup } from '../../api/types'
import { RUN_PREFILL_STATE, type RunPrefill } from './runPrefill'
import { choicesFromPrefill, readRunPrefill } from './runPrefill'
import { emptyChoices, serviceKey } from './runSelection'

const prefill: RunPrefill = {
  text: 'deploy backend 1.9.3 to dev',
  inputs: { workers: '6', reason: 'peak' },
  selection: [{ group: 'backends', version: '1.9.3', services: [] }],
  unresolved: [{ field: 'reason', value: 'later', reason: 'not a known input' }],
}

describe('readRunPrefill', () => {
  it('returns the prefill the palette put under the key in the location state', () => {
    expect(readRunPrefill({ [RUN_PREFILL_STATE]: prefill })).toEqual(prefill)
  })

  it('returns null when the state has no prefill', () => {
    expect(readRunPrefill(null)).toBeNull()
    expect(readRunPrefill({ job: 'deploy-backend' })).toBeNull()
  })

  it('returns null for a prefill whose inputs hold a number', () => {
    const malformed = { ...prefill, inputs: { workers: 6 } }
    expect(readRunPrefill({ [RUN_PREFILL_STATE]: malformed })).toBeNull()
  })
})

describe('choicesFromPrefill', () => {
  const backends: JobGroup = { id: 'backends', label: 'Backend services', services: ['backend-api', 'worker'], needs_version: true, line: 6 }
  const billing: JobGroup = { id: 'billing', label: 'Billing', services: ['billing'], needs_version: true, line: 9 }

  it('sets the group version and unticks the services the prefill leaves out', () => {
    const choices = choicesFromPrefill([backends, billing], {
      ...prefill,
      selection: [{ group: 'backends', version: '1.9.3', services: ['worker'] }],
    })
    expect(choices.versions).toEqual({ backends: '1.9.3' })
    expect(choices.unticked).toEqual({ [serviceKey(backends, 'backend-api')]: true })
  })

  it('leaves every service ticked and no version when the entry names neither', () => {
    const choices = choicesFromPrefill([backends], { ...prefill, selection: [{ group: 'backends', version: '', services: [] }] })
    expect(choices).toEqual(emptyChoices)
  })

  it('ignores a group the job does not have', () => {
    const choices = choicesFromPrefill([backends], { ...prefill, selection: [{ group: 'unknown', version: '2.0.0', services: ['x'] }] })
    expect(choices).toEqual(emptyChoices)
  })
})
