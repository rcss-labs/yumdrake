import { afterEach, describe, expect, it, vi } from 'vitest'
import { MAX_RECENT } from './types'
import { loadRecent, recentKey, rememberRecent } from './recent'

afterEach(() => {
  localStorage.clear()
  vi.restoreAllMocks()
})

describe('recent palette entries', () => {
  it('starts empty', () => {
    expect(loadRecent(7)).toEqual([])
  })

  it('remembers newest first without duplicates', () => {
    rememberRecent(7, 'page:/jobs')
    rememberRecent(7, 'job:deploy-api')
    const list = rememberRecent(7, 'page:/jobs')

    expect(list).toEqual(['page:/jobs', 'job:deploy-api'])
    expect(loadRecent(7)).toEqual(['page:/jobs', 'job:deploy-api'])
  })

  it('keeps at most 8', () => {
    for (let index = 0; index < MAX_RECENT + 2; index++) {
      rememberRecent(7, `run:${index}`)
    }

    const list = loadRecent(7)
    expect(list).toHaveLength(MAX_RECENT)
    expect(list[0]).toBe(`run:${MAX_RECENT + 1}`)
    expect(list).not.toContain('run:0')
  })

  it("keeps each person's list apart", () => {
    rememberRecent(7, 'page:/jobs')
    rememberRecent(8, 'environment:prod')

    expect(loadRecent(7)).toEqual(['page:/jobs'])
    expect(loadRecent(8)).toEqual(['environment:prod'])
  })

  it('ignores bad JSON, a non-array and non-string entries', () => {
    const key = recentKey(7)

    localStorage.setItem(key, '{not json')
    expect(loadRecent(7)).toEqual([])

    localStorage.setItem(key, JSON.stringify({ 0: 'page:/jobs' }))
    expect(loadRecent(7)).toEqual([])

    localStorage.setItem(key, JSON.stringify(['page:/jobs', 42, null, 'run:1']))
    expect(loadRecent(7)).toEqual(['page:/jobs', 'run:1'])
  })

  it('still returns the list when storage throws', () => {
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('quota exceeded')
    })
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('storage blocked')
    })

    expect(rememberRecent(7, 'page:/jobs')).toEqual(['page:/jobs'])
    expect(loadRecent(7)).toEqual([])
  })
})
