import { describe, expect, it } from 'vitest'
import type { JobDetail, Service } from '../api/types'

describe('the mock API', () => {

  it('sends [] on the wire for the lists of a parsed service and job that hold nothing, as the Go server does', async () => {
    // Raw fetch, so that nothing between the mock and the test turns a null into [].
    const wire = async <T,>(path: string): Promise<T> => (await fetch(path)).json() as Promise<T>
    const service = await wire<Service>('/api/v1/inventory/services/billing')
    expect(service.environments['hetzner-01']?.env_files).toEqual([])
    const backend = await wire<Service>('/api/v1/inventory/services/backend-api')
    expect(backend.environments['hetzner-01']?.tomls).toEqual([])
    const job = await wire<JobDetail>('/api/v1/jobs/1')
    expect(job.definition?.steps[0]?.needs).toEqual([])
  })

  it('sends an environment that never had a run with no run id and an empty state, as the Go server does', async () => {
    const wire = (await (await fetch('/api/v1/analytics/overview')).json()) as { environments: { run_id: number | null; state: string }[] }
    const never = wire.environments.find((environment) => environment.run_id === null)
    expect(never?.state).toBe('')
  })

  it('sends [] on the wire for the locks of a run that holds none, as the Go server does', async () => {
    const run = (await (await fetch('/api/v1/runs/109')).json()) as { locks: unknown }
    expect(run.locks).toEqual([])
  })
})
