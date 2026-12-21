import { describe, expect, it } from 'vitest'
import type { EnvironmentSummary, JobSummary, Me, ServiceSummary } from '../../api/types'
import { adminMe, assistantStatusFixture, devFreezerMe, viewerMe } from '../../test/fixtures'
import { adminSections } from '../admin/sections'
import { navGroups } from '../../shell/nav'
import { buildItems } from './items'
import type { PaletteSources } from './types'

function job(overrides: Partial<JobSummary> = {}): JobSummary {
  return {
    id: 1,
    job_id: 'deploy-api',
    title: 'Deploy API',
    folder_id: 2,
    folder: 'Backend',
    repo: 'example-org/deploy-jobs',
    branch: 'main',
    path: 'jobs/deploy-api.yaml',
    runnable: true,
    commit: '1111111111111111111111111111111111111111',
    synced_at: null,
    checked_at: null,
    problem_count: 0,
    pending_folder: '',
    sync_error: '',
    sync_error_at: null,
    services: 1,
    approval_labels: [],
    labels: ['prod'],
    ...overrides,
  }
}

function environment(overrides: Partial<EnvironmentSummary> = {}): EnvironmentSummary {
  return { name: 'prod-eu', label: 'prod', aws_account: '111122223333', config_fallback: false, ...overrides }
}

function service(overrides: Partial<ServiceSummary> = {}): ServiceSummary {
  return { name: 'billing', environments: ['dev', 'prod'], file: 'services/billing.yaml', blocks: {}, source: '', ...overrides }
}

function sources(overrides: Partial<PaletteSources> = {}): PaletteSources {
  return {
    me: viewerMe,
    jobs: [],
    environments: [],
    services: [],
    assistantVisible: false,
    assistantStatus: undefined,
    ...overrides,
  }
}

function withGrant(action: Me['grants'][number]['action'], scope: Partial<Me['grants'][number]>): Me {
  return {
    id: 21,
    email: 'ops@example.com',
    name: 'Ops Person',
    admin: false,
    source: 'local',
    grants: [{ action, label: '', environment: '', folder_id: 0, ...scope }],
  }
}

const idsOf = (sourcesUnderTest: PaletteSources) => buildItems(sourcesUnderTest).map((item) => item.id)

describe('buildItems', () => {
  it('an admin gets every page, admin sections and profile', () => {
    const ids = idsOf(sources({ me: adminMe, assistantStatus: { ...assistantStatusFixture, available: true }, assistantVisible: true }))

    for (const item of navGroups.flat()) {
      expect(ids).toContain(`page:${item.to}`)
    }
    for (const section of adminSections) {
      expect(ids).toContain(`page:/admin/${section.slug}`)
    }
    expect(ids).toContain('page:/profile')
  })

  it('a person without view_inventory gets no Inventory page and no Admin', () => {
    const ids = idsOf(sources({ me: viewerMe }))

    expect(ids).not.toContain('page:/inventory')
    expect(ids).toContain('page:/jobs')
    expect(ids.filter((id) => id.startsWith('page:/admin/'))).toEqual([])
    expect(ids).toContain('page:/profile')
  })

  it('the assistant admin section needs status.available', () => {
    const withoutStatus = idsOf(sources({ me: adminMe, assistantStatus: undefined }))
    const unavailable = idsOf(sources({ me: adminMe, assistantStatus: { ...assistantStatusFixture, available: false } }))
    const available = idsOf(sources({ me: adminMe, assistantStatus: { ...assistantStatusFixture, available: true } }))

    expect(withoutStatus).not.toContain('page:/admin/assistant')
    expect(unavailable).not.toContain('page:/admin/assistant')
    expect(available).toContain('page:/admin/assistant')
  })

  it('jobs, services and environments become entries with their targets', () => {
    const items = buildItems(
      sources({
        me: adminMe,
        jobs: [job({ folder: '' })],
        services: [service()],
        environments: [environment()],
      }),
    )

    expect(items).toContainEqual({
      id: 'job:deploy-api',
      kind: 'job',
      title: 'Deploy API',
      keywords: ['deploy-api'],
      target: { kind: 'navigate', to: '/jobs/deploy-api' },
    })
    expect(items.find((item) => item.id === 'job:deploy-api')?.subtitle).toBeUndefined()
    expect(items).toContainEqual({
      id: 'service:billing',
      kind: 'service',
      title: 'billing',
      subtitle: 'dev, prod',
      target: { kind: 'navigate', to: '/services/billing' },
    })
    expect(items).toContainEqual({
      id: 'environment:prod-eu',
      kind: 'environment',
      title: 'prod-eu',
      subtitle: 'Runs in prod-eu, label prod',
      keywords: ['prod'],
      target: { kind: 'navigate', to: '/runs?environment=prod-eu' },
    })
  })

  it('a job without job_id is left out', () => {
    const ids = idsOf(sources({ me: adminMe, jobs: [job({ job_id: '', title: 'Nameless' })] }))

    expect(ids.some((id) => id.startsWith('job:'))).toBe(false)
    expect(ids.some((id) => id.startsWith('action:run:'))).toBe(false)
  })

  it('Run is offered only where a grant matches label, environment and folder', () => {
    const me = withGrant('run', { label: 'prod', folder_id: 2 })
    const items = sources({
      me,
      jobs: [job({ job_id: 'in-folder', folder_id: 2 }), job({ job_id: 'other-folder', folder_id: 3 })],
      environments: [environment()],
    })

    const ids = idsOf(items)

    expect(ids).toContain('action:run:in-folder')
    expect(ids).not.toContain('action:run:other-folder')
    expect(buildItems(items).find((item) => item.id === 'action:run:in-folder')).toEqual({
      id: 'action:run:in-folder',
      kind: 'action',
      title: 'Run Deploy API',
      subtitle: 'Opens the Run tab',
      target: { kind: 'navigate', to: '/jobs/in-folder?tab=run&env=prod-eu' },
    })
  })

  it('Run opens the Run tab on the first environment the person may run in', () => {
    const items = sources({
      me: withGrant('run', { environment: 'prod-us' }),
      jobs: [job()],
      environments: [environment({ name: 'prod-eu' }), environment({ name: 'prod-us' })],
    })

    const run = buildItems(items).find((item) => item.id === 'action:run:deploy-api')

    expect(run?.target).toEqual({ kind: 'navigate', to: '/jobs/deploy-api?tab=run&env=prod-us' })
  })

  it('Run is not offered when the job labels match no environment the person may run in', () => {
    const ids = idsOf(
      sources({
        me: withGrant('run', { label: 'prod' }),
        jobs: [job({ labels: ['dev'] })],
        environments: [environment({ name: 'dev-1', label: 'dev' }), environment({ name: 'prod-eu', label: 'prod' })],
      }),
    )

    expect(ids.some((id) => id.startsWith('action:run:'))).toBe(false)
  })

  it('Run is not offered for a job that is not runnable', () => {
    const ids = idsOf(
      sources({ me: adminMe, jobs: [job({ runnable: false })], environments: [environment()] }),
    )

    expect(ids).not.toContain('action:run:deploy-api')
  })

  it('Freeze is offered only for environments the grant covers', () => {
    const ids = idsOf(
      sources({
        me: devFreezerMe,
        environments: [environment({ name: 'dev-1', label: 'dev' }), environment({ name: 'prod-eu', label: 'prod' })],
      }),
    )

    expect(ids).toContain('action:freeze:dev-1')
    expect(ids).not.toContain('action:freeze:prod-eu')
  })

  it('Ask is offered only when the assistant is visible', () => {
    const visible = buildItems(sources({ me: adminMe, assistantVisible: true }))
    const hidden = buildItems(sources({ me: adminMe, assistantVisible: false }))

    expect(visible.find((item) => item.id === 'action:ask')).toEqual({
      id: 'action:ask',
      kind: 'action',
      title: 'Ask Yumdrake',
      subtitle: 'Opens the assistant',
      target: { kind: 'ask' },
    })
    expect(hidden.some((item) => item.id === 'action:ask')).toBe(false)
  })

  it('Ask is not offered when an admin turned off asking', () => {
    const off = buildItems(sources({ me: adminMe, assistantVisible: true, assistantStatus: { ...assistantStatusFixture, features_off: ['ask'] } }))
    expect(off.some((item) => item.id === 'action:ask')).toBe(false)
  })
})
