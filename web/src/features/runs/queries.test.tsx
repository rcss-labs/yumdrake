import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { describe, expect, it } from 'vitest'
import { requests } from '../../test/server'
import { runsPath, useJobVersions } from './queries'

function wrapper({ children }: { children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>
}

describe('useJobVersions', () => {
  // The schedule form has no environment while the inventory loads; the server refuses an empty one.
  it('asks for no versions until an environment is chosen', async () => {
    const { result } = renderHook(() => useJobVersions('deploy-backend', ''), { wrapper })
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(result.current.fetchStatus).toBe('idle')
    expect(requests.filter((request) => request.path.endsWith('/versions'))).toEqual([])
  })
})

describe('runsPath', () => {
  it('writes the filters that are set, repeating state', () => {
    expect(runsPath()).toBe('/api/v1/runs')
    expect(runsPath({ job: 3, environment: 'prod-01', q: 'billing', state: ['failed', 'cancelled'], before: 50, limit: 25 })).toBe(
      '/api/v1/runs?job=3&environment=prod-01&q=billing&state=failed&state=cancelled&before=50&limit=25',
    )
  })
})

describe('runsPath with several values and an order', () => {
  it('repeats environment, label, job, by and state, and writes the order and the offset', () => {
    expect(
      runsPath({ job: [3, 4], environment: ['a', 'b'], label: ['dev'], by: [7], state: ['failed'], sort: 'duration', dir: 'asc', offset: 50, limit: 25 }),
    ).toBe('/api/v1/runs?job=3&job=4&environment=a&environment=b&label=dev&by=7&state=failed&sort=duration&dir=asc&offset=50&limit=25')
  })
})
