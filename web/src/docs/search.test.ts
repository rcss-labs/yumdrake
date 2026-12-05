import { describe, expect, it } from 'vitest'
import { searchGuides, searchReference } from './search'

describe('search', () => {
  it('needs every word, in any case', () => {
    const slugs = searchGuides('RESTORE version').map((hit) => hit.guide.slug)
    expect(slugs).toContain('restore-a-previous-version')
    expect(searchGuides('restore zzzzqqqq')).toEqual([])
  })

  it('puts a title match before a body match', () => {
    const hits = searchGuides('trigger')
    expect(hits[0]?.guide.slug).toBe('start-a-run-from-a-trigger')
    expect(hits[0]?.tier).toBe(0)
    expect(hits.some((hit) => hit.tier === 2)).toBe(true)
    const tiers = hits.map((hit) => hit.tier)
    expect(tiers).toEqual([...tiers].sort())
  })

  it('finds a guide by a heading and by body text', () => {
    expect(searchGuides('checking an address').map((hit) => hit.guide.slug)).toContain('write-the-yaml-files')
  })

  it('finds a step by its id first and by its section text after', () => {
    const hits = searchReference('run-job')
    expect(hits[0]?.entry.id).toBe('run-job')
    expect(hits[0]?.tier).toBe(0)
    expect(searchReference('cloudfront').map((hit) => hit.entry.id)).toContain('cf-invalidation')
  })

  it.each(['.*', '(', '[', '\\', '+', 'a', ' ', ''])('takes %j as plain text: no error, no regular expression', (text) => {
    expect(() => searchGuides(text)).not.toThrow()
    expect(() => searchReference(text)).not.toThrow()
  })

  it('finds nothing for empty text', () => {
    expect(searchGuides('   ')).toEqual([])
    expect(searchReference('')).toEqual([])
  })

  it('answers a one-letter search over every document quickly', () => {
    const started = performance.now()
    searchGuides('e')
    searchReference('e')
    expect(performance.now() - started).toBeLessThan(500)
  })
})
