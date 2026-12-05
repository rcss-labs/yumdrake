import { describe, expect, it } from 'vitest'
import { jobBlock, serviceBlock, stepBlock, stepUse } from './uses'

describe('where a step or block really is used', () => {
  it('finds a step by its use line, not by the word in another field', () => {
    expect(stepUse('run-job')('  - name: a\n    use: run-job\n    job: b')).toBe(true)
    expect(stepUse('run-job')('  - name: a\n    use: ecs-deploy\n    job: run-job')).toBe(false)
  })

  it('finds a job block only at column 0', () => {
    expect(jobBlock('inputs')('job: x\ninputs:\n  size:\n    type: number')).toBe(true)
    // the inputs: parameter of a run-job step is not the job block
    expect(jobBlock('inputs')('steps:\n  - name: a\n    use: run-job\n    inputs: { size: "4" }')).toBe(false)
    expect(jobBlock('approval')('approval:\n  labels: [prod]\n  when: x')).toBe(true)
  })

  it('finds a step block only among the fields of a step, with its shape', () => {
    const when = stepBlock('when', 'inline')
    expect(when('steps:\n  - name: a\n    use: verify\n    when: \'{label} == "prod"\'')).toBe(true)
    // the when: of an approval block is nested in a mapping, not a step field
    expect(when('approval:\n  labels: [prod]\n  when:\n    env: prod')).toBe(false)
    expect(when('approval:\n  when: x\nsteps:\n  - name: a\n    use: verify')).toBe(false)
    // a mapping value is not the inline condition of a step
    expect(when('  - name: a\n    use: verify\n    when:\n      env: prod')).toBe(false)
    expect(stepBlock('retry', 'mapping')('  - name: a\n    retry:\n      attempts: 2')).toBe(true)
    expect(stepBlock('needs', 'any')('- name: a\n  needs: [b]')).toBe(true)
  })

  it('finds include as a step of its own', () => {
    expect(stepBlock('include', 'any')('steps:\n  - include: shared/deploy.yaml\n    params: {}')).toBe(true)
    expect(stepBlock('include', 'any')('steps:\n  - name: a\n    use: verify')).toBe(false)
  })

  it('finds the health service block under an environment of a service file, not health: true on a step', () => {
    const health = serviceBlock('health')
    expect(health('environments:\n  dev-02:\n    ecs_service: x\n    health:\n      url: https://a')).toBe(true)
    expect(health('steps:\n  - name: check\n    use: verify\n    health: true')).toBe(false)
  })
})
