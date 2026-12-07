import { describe, expect, it } from 'vitest'
import type { JobRequirement } from '../../api/types'
import { requiresSentence, requiresSentences } from './requiresText'

const sameVersion: JobRequirement = {
  job: 'deploy-backends',
  environment: 'staging',
  when_labels: ['prod'],
  same_version: true,
  within_text: '7d',
}

describe('requiresSentence', () => {
  it('names the same-version rule with its window', () => {
    expect(requiresSentence(sameVersion)).toBe(
      'In prod: needs deploy-backends succeeded in staging with the same version, within 7d.',
    )
  })

  it('omits the window when the entry has no limit', () => {
    expect(requiresSentence({ ...sameVersion, within_text: undefined })).toBe(
      'In prod: needs deploy-backends succeeded in staging with the same version.',
    )
  })

  it('states a run of the job within a window when the version is not shared', () => {
    expect(
      requiresSentence({
        job: 'backup-db',
        environment: 'prod',
        when_labels: ['prod'],
        same_version: false,
        within_text: '1h',
      }),
    ).toBe('In prod: needs a run of backup-db succeeded in prod within 1h.')
  })

  it('lists every when label, comma separated, and names a label target', () => {
    expect(requiresSentence({ ...sameVersion, label: 'staging', environment: undefined, when_labels: ['prod', 'prod-eu'] })).toBe(
      'In prod, prod-eu: needs deploy-backends succeeded in staging with the same version, within 7d.',
    )
  })
})

describe('requiresSentences', () => {
  it('returns one sentence per entry, in order', () => {
    expect(requiresSentences([sameVersion, { ...sameVersion, job: 'other' }])).toEqual([
      'In prod: needs deploy-backends succeeded in staging with the same version, within 7d.',
      'In prod: needs other succeeded in staging with the same version, within 7d.',
    ])
  })

  it('returns nothing when the job has no requires or an empty list', () => {
    expect(requiresSentences(undefined)).toEqual([])
    expect(requiresSentences([])).toEqual([])
  })
})
