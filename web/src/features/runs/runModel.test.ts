import { describe, expect, it } from 'vitest'
import type { RunDetail, RunLeg, RunStep } from '../../api/types'
import { changedServices } from './runModel'

const step = (name: string, use: string): RunStep => ({ name, use, group: 'web', position: 1 }) as RunStep

const succeededLeg = (id: number, stepName: string, service: string): RunLeg =>
  ({ id, step: stepName, kind: 'step', service, version: '1', state: 'succeeded', allowed: false }) as RunLeg

describe('changedServices', () => {
  it('counts a service whose route53-record step succeeded, but not one whose only succeeded step is a check', () => {
    const run = {
      steps: [step('shift', 'route53-record'), step('check', 'verify')],
      legs: [succeededLeg(1, 'shift', 'api'), succeededLeg(2, 'check', 'web')],
    } as unknown as RunDetail
    expect(changedServices(run)).toEqual(['api'])
  })
})
