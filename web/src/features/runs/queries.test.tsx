import { describe, expect, it } from 'vitest'
import { runsPath } from './queries'

describe('runsPath', () => {
  it('writes the filters that are set, repeating state', () => {
    expect(runsPath()).toBe('/api/v1/runs')
    expect(runsPath({ job: 3, environment: 'prod-01', q: 'billing', state: ['failed', 'cancelled'], before: 50, limit: 25 })).toBe(
      '/api/v1/runs?job=3&environment=prod-01&q=billing&state=failed&state=cancelled&before=50&limit=25',
    )
  })
})
