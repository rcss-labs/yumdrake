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

type SchemaNode = { type?: string; properties?: Record<string, SchemaNode>; patternProperties?: Record<string, SchemaNode>; $defs?: Record<string, SchemaNode> }

function readSchema(name: string): SchemaNode {
  return JSON.parse(readFileSync(join(import.meta.dirname, '..', '..', '..', 'schemas', name), 'utf8')) as SchemaNode
}

/** The keys whose value is a mapping or a list: the blocks of a file, as opposed to its single values. */
function blockKeys(node: SchemaNode | undefined): string[] {
  return Object.entries(node?.properties ?? {})
    .filter(([, value]) => value.type === 'object' || value.type === 'array')
    .map(([key]) => key)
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

  it('counts something as new only from the first new date and for 30 days', () => {
    expect(isRecent('2026-12-02', new Date('2026-12-03T12:00:00'))).toBe(false)
    expect(isRecent('2026-12-02', new Date('2026-12-05T12:00:00'))).toBe(false)
    expect(isRecent('2026-12-03', new Date('2026-12-05T12:00:00'))).toBe(true)
    expect(isRecent('2026-12-04', new Date('2026-12-20T12:00:00'))).toBe(true)
    expect(isRecent('2026-12-04', new Date('2027-01-03T12:00:00'))).toBe(true)
    expect(isRecent('2026-12-04', new Date('2027-01-10T12:00:00'))).toBe(false)
    expect(isRecent('2026-12-04', new Date('2026-01-10T12:00:00'))).toBe(false)
  })

  // A new block cannot be forgotten at the job level or the service level: its key must be in the catalog or
  // in the list below, which says it is described as part of the file's structure instead. Step-level blocks
  // cannot be told from the many other mapping-valued fields of a step, so they are not detected here.
  it('has an entry for every block of a job file and of a service environment, or says why not', () => {
    const jobStructure = ['environment', 'groups', 'steps']
    const serviceStructure = ['vars', 'ec2', 'rds', 'asg', 'lambda', 'logs', 'events', 'env_files', 'tomls']
    const ids = (kind: string) => reference.filter((entry) => entry.kind === kind).map((entry) => entry.key ?? entry.id)
    const job = readSchema('job.schema.json')
    const service = readSchema('service.schema.json')
    const environment = Object.values(service.properties?.environments?.patternProperties ?? {})[0]
    const missingJob = blockKeys(job).filter((key) => !ids('job block').includes(key) && !jobStructure.includes(key))
    const missingService = blockKeys(environment).filter((key) => !ids('service block').includes(key) && !serviceStructure.includes(key))
    expect(missingJob, 'job-level blocks with no catalog entry').toEqual([])
    expect(missingService, 'service-level blocks with no catalog entry').toEqual([])
    // and everything the catalog claims is in the schemas
    expect(ids('job block').filter((id) => !(id in (job.properties ?? {})))).toEqual([])
    expect(ids('service block').filter((id) => !(id in (environment?.properties ?? {})))).toEqual([])
    const stepFields = job.$defs?.step?.properties ?? {}
    expect(ids('step block').filter((id) => !(id in stepFields) && !(id in (job.$defs ?? {})))).toEqual([])
  })
})
