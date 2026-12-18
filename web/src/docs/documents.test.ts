import { describe, expect, it } from 'vitest'
import { guides, reference } from './catalog'
import {
  guideBySlug,
  guideDocs,
  guidesUsing,
  guideTitle,
  referenceById,
  referenceDocs,
  referenceUsedIn,
  resolveDocLink,
  unresolvedLinks,
} from './documents'

describe('the loaded documents', () => {
  it('has a document for every guide of the catalog, in catalog order, titled by its first heading', () => {
    expect(guideDocs.map((guide) => `${guide.slug}.md`)).toEqual(guides.map((guide) => guide.file))
    expect(guideBySlug('write-the-yaml-files')?.title).toBe('Write the YAML files')
    expect(guideBySlug('deploy-from-the-web')?.title).toBe('Deploy from the web')
    expect(guideBySlug('nope')).toBeUndefined()
  })

  it('shows the file name for a guide without a first heading, instead of failing', () => {
    expect(guideTitle('no-title.md', 'Just text.\n\n## Not first level')).toBe('no-title.md')
    expect(guideTitle('x.md', '# Same\n')).toBe(guideTitle('y.md', '# Same\n'))
  })

  it('gives each reference entry the real text of its sections', () => {
    const runJob = referenceById('run-job')
    expect(runJob?.sections).toHaveLength(1)
    expect(runJob?.sections[0]?.source).toContain('job:')
    expect(referenceById('ecs-deploy')?.sections[0]?.source).toContain('ecs-deploy')
    expect(referenceById('on_success')?.sections[0]?.id).toBe(referenceById('always')?.sections[0]?.id)
    expect(referenceDocs.filter((entry) => entry.sections.some((section) => section.source.trim() === ''))).toEqual([])
    expect(referenceDocs).toHaveLength(reference.length)
  })

  it('derives the steps and blocks a guide uses from its code blocks', () => {
    const release = referenceUsedIn('build-a-release-from-several-jobs').map((entry) => entry.id)
    expect(release).toContain('run-job')
    expect(release).toContain('needs')
    const trigger = referenceUsedIn('start-a-run-from-a-trigger').map((entry) => entry.id)
    expect(trigger).toContain('triggers')
    expect(trigger).not.toContain('run-job')
  })

  it('derives the guides that use an entry, in catalog order', () => {
    const slugs = guidesUsing('run-job').map((guide) => guide.slug)
    expect(slugs).toContain('build-a-release-from-several-jobs')
    expect(slugs).not.toContain('start-a-run-from-a-trigger')
    expect(slugs).toEqual(guideDocs.filter((guide) => slugs.includes(guide.slug)).map((guide) => guide.slug))
  })
})

describe('links inside documents', () => {
  it('turns a link to a guide into an address of the application, with a heading that exists', () => {
    expect(resolveDocLink('how-to/a.md', 'write-the-yaml-files.md#recipes')).toBe('/how-to/write-the-yaml-files#recipes')
    expect(resolveDocLink('yaml-reference.md', 'how-to/deploy-from-the-web.md')).toBe('/how-to/deploy-from-the-web')
    expect(resolveDocLink('how-to/a.md', 'write-the-yaml-files.md#no-such-heading')).toBeUndefined()
  })

  it('turns a link to a heading of the YAML reference into its entry', () => {
    expect(resolveDocLink('how-to/a.md', '../yaml-reference.md#outputs')).toBe('/reference/outputs')
    expect(resolveDocLink('how-to/a.md', '../yaml-reference.md#the-workspace')).toBeUndefined()
  })

  it('leaves a link to a document that is not in the application as text', () => {
    expect(resolveDocLink('how-to/a.md', '../cli-reference.md#x')).toBeUndefined()
    expect(resolveDocLink('how-to/a.md', 'javascript:alert(1)')).toBeUndefined()
  })

  it('keeps a link to a heading shown on the same screen as an anchor', () => {
    expect(resolveDocLink('yaml-reference.md', '#local', new Set(['local']))).toBe('#local')
  })

  it('has no relative link to a guide or the reference in any shown text that leads nowhere', () => {
    expect(unresolvedLinks()).toEqual([])
  })
})

describe('the steps and blocks a guide uses, read against the real guides', () => {
  const used = (slug: string) => referenceUsedIn(slug).map((entry) => entry.id)

  it('does not list when for a guide that only has the nested when of an approval block', () => {
    for (const slug of ['require-approvals', 'deploy-a-frontend', 'set-up-slack-notifications']) {
      expect(used(slug), slug).not.toContain('when')
    }
  })

  it('does not list the inputs block for a guide whose run-job step only passes inputs', () => {
    expect(used('build-a-release-from-several-jobs')).not.toContain('inputs')
  })

  it('does not list health for a guide that only writes health: true on a verify step', () => {
    expect(used('stop-and-start-services')).not.toContain('health')
  })

  it('still lists each where it is used', () => {
    expect(used('write-the-yaml-files')).toEqual(expect.arrayContaining(['when', 'health', 'retry', 'needs']))
    expect(used('start-a-run-from-a-trigger')).toContain('triggers')
    expect(used('require-approvals')).toContain('job-approval')
  })
})
