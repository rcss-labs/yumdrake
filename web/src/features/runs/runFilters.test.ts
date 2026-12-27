import { describe, expect, it } from 'vitest'
import { statesOfStatuses } from './runFilters'

describe('statesOfStatuses', () => {
  it('joins the states of the chosen statuses', () => {
    expect(statesOfStatuses(['succeeded', 'running'])).toEqual(['succeeded', 'queued', 'running', 'cancelling'])
    expect(statesOfStatuses(undefined)).toEqual([])
  })

  it('ignores a value that is no status, also one that every object has', () => {
    expect(statesOfStatuses(['constructor', 'toString', '__proto__', 'hasOwnProperty', 'nonsense'])).toEqual([])
    expect(statesOfStatuses(['constructor', 'succeeded'])).toEqual(['succeeded'])
  })
})
