import { describe, expect, it } from 'vitest'
import type { ServiceEnvironment, ServiceSummary } from '../../api/types'
import { environmentBlock } from './serviceYaml'

const source = [
  'apiVersion: yumdrake/v1', // 1
  'kind: Service', // 2
  'name: demo', // 3
  'environments:', // 4
  '  dev:', // 5
  '    ecs_service: demo-dev', // 6
  '    ecr_repository: "1.dkr.ecr.eu-central-1.amazonaws.com/demo"', // 7
  '',
  '  # the staging one',
  '  stage:', // 10
  '    ecs_service: demo-stage', // 11
  '    env_files:',
  '      - name: demo.env',
  '        source: a/b/c.env',
  '  prod:', // 15
  '    ecs_service: demo-prod', // 16
  '    ecr_repository: x/demo', // 17
  '',
  '',
].join('\n')

function summary(env: string, line: number, extra: string[] = []): ServiceSummary {
  const block: ServiceEnvironment = { ecs_service: '', ecr_repository: '', env_files: [], tomls: [], line }
  return {
    name: 'demo',
    environments: [env, ...extra],
    file: 'services/demo.yaml',
    blocks: { [env]: block },
    source,
  }
}

describe('environmentBlock', () => {
  it('returns only the lines of an environment that has others after it', () => {
    expect(environmentBlock(source, summary('dev', 6), 'dev')).toBe(
      ['  dev:', '    ecs_service: demo-dev', '    ecr_repository: "1.dkr.ecr.eu-central-1.amazonaws.com/demo"'].join('\n'),
    )
  })

  it('returns a middle environment up to the next environment key', () => {
    expect(environmentBlock(source, summary('stage', 11), 'stage')).toBe(
      ['  stage:', '    ecs_service: demo-stage', '    env_files:', '      - name: demo.env', '        source: a/b/c.env'].join('\n'),
    )
  })

  it('runs the last environment to the end of the file without trailing blank lines', () => {
    expect(environmentBlock(source, summary('prod', 16), 'prod')).toBe(
      ['  prod:', '    ecs_service: demo-prod', '    ecr_repository: x/demo'].join('\n'),
    )
  })

  it('stops before the next top-level key', () => {
    const text = 'environments:\n  only:\n    ecs_service: a\nother: 1\n'
    expect(environmentBlock(text, summary('only', 3), 'only')).toBe('  only:\n    ecs_service: a')
  })

  it('handles a single environment', () => {
    const text = 'name: demo\nenvironments:\n  only:\n    ecs_service: a\n    ecr_repository: b\n'
    expect(environmentBlock(text, summary('only', 4), 'only')).toBe('  only:\n    ecs_service: a\n    ecr_repository: b')
  })

  it('starts at the key when line points at the key itself', () => {
    expect(environmentBlock(source, summary('stage', 10), 'stage')).toBe(environmentBlock(source, summary('stage', 11), 'stage'))
  })

  it('returns the whole source when the line is 0, unknown, or the key cannot be found', () => {
    expect(environmentBlock(source, summary('dev', 0), 'dev')).toBe(source)
    expect(environmentBlock(source, summary('dev', 999), 'dev')).toBe(source)
    expect(environmentBlock(source, summary('dev', 6), 'missing')).toBe(source)
    expect(environmentBlock(source, summary('qa', 6), 'qa')).toBe(source)
  })
})

describe('environmentBlock for a service without ECS fields', () => {
  const text = ['name: site', 'environments:', '  prod:', '    vars:', '      BUCKET: site-bucket', '      DEV: "x"', '  dev:', '    vars:', '      BUCKET: dev-bucket', ''].join('\n')
  const block: ServiceEnvironment = { ecs_service: '', ecr_repository: '', vars: { BUCKET: 'site-bucket' }, env_files: [], tomls: [], line: 4 }

  it('returns the block that starts with vars, including its nested names', () => {
    const service: ServiceSummary = { name: 'site', environments: ['prod'], file: 'services/site.yaml', blocks: { prod: block }, source: text }
    expect(environmentBlock(text, service, 'prod')).toBe(['  prod:', '    vars:', '      BUCKET: site-bucket', '      DEV: "x"'].join('\n'))
  })
})
