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
  it.each<[string, JobRequirement, string]>([
    [
      'names the same-version rule with its window',
      sameVersion,
      'In prod: needs deploy-backends succeeded in staging with the same version, within 7d.',
    ],
    [
      'omits the window when the entry has no limit',
      { ...sameVersion, within_text: undefined },
      'In prod: needs deploy-backends succeeded in staging with the same version.',
    ],
    [
      'states a run of the job within a window when the version is not shared',
      { job: 'backup-db', environment: 'prod', when_labels: ['prod'], same_version: false, within_text: '1h' },
      'In prod: needs a run of backup-db succeeded in prod within 1h.',
    ],
    [
      'lists every when label, comma separated, and names a label target',
      { ...sameVersion, label: 'staging', environment: undefined, when_labels: ['prod', 'prod-eu'] },
      'In prod, prod-eu: needs deploy-backends succeeded in staging with the same version, within 7d.',
    ],
  ])('%s', (_name, requirement, sentence) => {
    expect(requiresSentence(requirement)).toBe(sentence)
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
