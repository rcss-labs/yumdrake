import { describe, expect, it } from 'vitest'
import { describePage } from './context'

describe('describePage', () => {
  it('names the page the way the panel and the history say it', () => {
    expect(describePage({ page: 'run', run_id: 4821 })).toBe('Run #4821')
    expect(describePage({ page: 'job', job_id: 13 })).toBe('Job #13')
    expect(describePage({ page: 'approval', run_id: 4817 })).toBe('Approval #4817')
    expect(describePage({ page: 'approval' })).toBe('Approvals')
    expect(describePage({ page: 'inventory' })).toBe('Inventory')
    expect(describePage({ page: 'overview' })).toBe('Overview')
    expect(describePage({ page: 'queue' })).toBe('Queue')
    expect(describePage({ page: 'other' })).toBe('Yumdrake')
  })

  it('a run page without its id yet is just Run', () => {
    expect(describePage({ page: 'run' })).toBe('Run')
  })
})
