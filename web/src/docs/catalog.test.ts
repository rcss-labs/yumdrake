import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import { markdownHeadings } from '../ui/Markdown'
import { groups, guides, isRecent, reference } from './catalog'

const docsRoot = join(import.meta.dirname, '..', '..', '..', 'Yumdrake Docs')

function stepActions(): string[] {
  const schema = JSON.parse(readFileSync(join(import.meta.dirname, '..', '..', '..', 'schemas', 'steps.schema.json'), 'utf8'))
  return schema.$defs.step.properties.use.enum as string[]
}

describe('the how-to catalog', () => {
  it('lists every guide of the documentation folder exactly once, and only files that exist', () => {
    const onDisk = readdirSync(join(docsRoot, 'how-to')).filter((name) => name.endsWith('.md')).sort()
    const listed = guides.map((guide) => guide.file)
    expect(listed.filter((file, index) => listed.indexOf(file) !== index), 'listed twice').toEqual([])
    expect(onDisk.filter((file) => !listed.includes(file)), 'in how-to/ but not in the catalog').toEqual([])
    expect(listed.filter((file) => !onDisk.includes(file)), 'in the catalog but not in how-to/').toEqual([])
  })

  it('gives every guide a known group, a summary and a date, and every group a guide', () => {
    const ids = groups.map((group) => group.id)
    for (const guide of guides) {
      expect(ids, guide.file).toContain(guide.group)
      expect(guide.summary, guide.file).not.toBe('')
      expect(guide.added, guide.file).toMatch(/^\d{4}-\d{2}-\d{2}$/)
    }
    for (const group of groups) {
      expect(guides.some((guide) => guide.group === group.id), `no guide in ${group.name}`).toBe(true)
    }
  })

  it('has an entry for every step action of the steps schema', () => {
    const ids = reference.map((entry) => entry.id)
    expect(stepActions().filter((action) => !ids.includes(action)), 'steps with no reference entry').toEqual([])
    expect(reference.filter((entry) => entry.kind === 'step').map((entry) => entry.id).sort()).toEqual([...stepActions()].sort())
  })

  it('has unique entry ids and a source section for each', () => {
    const ids = reference.map((entry) => entry.id)
    expect(ids.filter((id, index) => ids.indexOf(id) !== index)).toEqual([])
    for (const entry of reference) expect(entry.sources.length, entry.id).toBeGreaterThan(0)
  })

  it('names, for each entry, headings that exist in their document', () => {
    for (const entry of reference) {
      for (const source of entry.sources) {
        const text = readFileSync(join(docsRoot, source.doc), 'utf8')
        const found = markdownHeadings(text).filter((heading) => heading.text === source.heading)
        expect(found.length, `${entry.id}: no heading "${source.heading}" in ${source.doc}`).toBeGreaterThan(source.nth ?? 0)
      }
    }
  })

  it('counts an entry or guide as new for 45 days', () => {
    const today = new Date('2026-12-05T12:00:00')
    expect(isRecent('2026-12-05', today)).toBe(true)
    expect(isRecent('2026-10-21', today)).toBe(true)
    expect(isRecent('2026-10-20', today)).toBe(false)
  })
})
