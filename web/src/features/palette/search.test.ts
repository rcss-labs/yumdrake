import { describe, expect, it } from 'vitest'
import { runItem } from './items'
import { runNumberFrom, searchItems } from './search'
import type { PaletteItem } from './types'

function job(id: string, title: string, subtitle?: string, keywords?: string[]): PaletteItem {
  return { id: `job:${id}`, kind: 'job', title, subtitle, keywords, target: { kind: 'navigate', to: `/jobs/${id}` } }
}

const deployApi = job('deploy-api', 'Deploy API', 'apps/api', ['deploy-api'])
const backup = job('backup', 'Backup nightly')
const nightlyBackup = job('nightly', 'Nightly backup')
const scrubba = job('scrub', 'Scrubba')
const jobsPage: PaletteItem = { id: 'page:/jobs', kind: 'page', title: 'Jobs', target: { kind: 'navigate', to: '/jobs' } }
const webService: PaletteItem = {
  id: 'service:web',
  kind: 'service',
  title: 'web',
  subtitle: 'prod, staging',
  target: { kind: 'navigate', to: '/services/web' },
}

describe('searchItems', () => {
  it('empty query lists recent entries first, then the rest in order', () => {
    const items = [deployApi, backup, nightlyBackup, jobsPage]
    const ids = searchItems(items, '  ', ['job:nightly', 'page:/jobs'], 50).map((item) => item.id)
    expect(ids).toEqual(['job:nightly', 'page:/jobs', 'job:deploy-api', 'job:backup'])
  })

  it('recent ids that no longer resolve are skipped', () => {
    const items = [deployApi, backup]
    const ids = searchItems(items, '', ['job:gone', 'job:backup'], 50).map((item) => item.id)
    expect(ids).toEqual(['job:backup', 'job:deploy-api'])
  })

  it('a recent run id is rebuilt', () => {
    expect(searchItems([], '', ['run:42'], 50)).toEqual([runItem(42)])
  })

  it('every word must match, in any field', () => {
    const items = [deployApi, webService]
    expect(searchItems(items, 'deploy apps', [], 50).map((item) => item.id)).toEqual(['job:deploy-api'])
    expect(searchItems(items, 'deploy staging', [], 50)).toEqual([])
    expect(searchItems(items, 'web prod', [], 50).map((item) => item.id)).toEqual(['service:web'])
  })

  it('matching ignores case', () => {
    expect(searchItems([deployApi, backup], 'DEPLOY', [], 50).map((item) => item.id)).toEqual(['job:deploy-api'])
  })

  it('a title prefix ranks above a word start, which ranks above a substring', () => {
    const items = [scrubba, nightlyBackup, backup]
    const ids = searchItems(items, 'ba', [], 50).map((item) => item.id)
    expect(ids).toEqual(['job:backup', 'job:nightly', 'job:scrub'])
  })

  it('a recent match ranks above a better non-recent match', () => {
    const items = [backup, scrubba]
    const ids = searchItems(items, 'ba', ['job:scrub'], 50).map((item) => item.id)
    expect(ids).toEqual(['job:scrub', 'job:backup'])
  })

  it('a number query offers that run first', () => {
    const items = [deployApi, { ...runItem(42), title: 'Old run 42' }, runItem(7)]
    const result = searchItems(items, '#42', [], 50)
    expect(result[0]).toEqual(runItem(42))
    expect(result.filter((item) => item.id === 'run:42')).toHaveLength(1)
  })

  it('the result is cut to the limit', () => {
    const items = [deployApi, backup, nightlyBackup, jobsPage]
    expect(searchItems(items, '', [], 2).map((item) => item.id)).toEqual(['job:deploy-api', 'job:backup'])
    expect(searchItems(items, 'b', [], 1)).toHaveLength(1)
  })
})

describe('runNumberFrom', () => {
  it('reads 42, #42 and "# 42"', () => {
    expect(runNumberFrom('42')).toBe(42)
    expect(runNumberFrom('#42')).toBe(42)
    expect(runNumberFrom('# 42')).toBe(42)
  })

  it('refuses 0, -1, 4a, empty and 10 digits', () => {
    expect(runNumberFrom('0')).toBeNull()
    expect(runNumberFrom('-1')).toBeNull()
    expect(runNumberFrom('4a')).toBeNull()
    expect(runNumberFrom('')).toBeNull()
    expect(runNumberFrom('1234567890')).toBeNull()
  })
})
