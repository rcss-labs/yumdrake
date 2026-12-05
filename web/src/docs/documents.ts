import { markdownHeadings, markdownSection, type MarkdownHeading } from '../ui/Markdown'
import { guides, reference, type GuideEntry, type ReferenceEntry } from './catalog'

// The documentation folder is the only copy of the text; the build reads it as text. Everything is loaded
// together: the screens that need it are one chunk, so a deep link has nothing more to wait for.
const loaded = import.meta.glob(['../../../Yumdrake Docs/how-to/*.md', '../../../Yumdrake Docs/yaml-reference.md'], {
  query: '?raw',
  import: 'default',
  eager: true,
}) as Record<string, string>

const docsPrefix = '../../../Yumdrake Docs/'
const texts = new Map(Object.entries(loaded).map(([path, text]) => [path.slice(docsPrefix.length), text]))

const headingCache = new Map<string, MarkdownHeading[]>()
function headingsOfText(key: string, text: string): MarkdownHeading[] {
  let headings = headingCache.get(key)
  if (!headings) {
    headings = markdownHeadings(text)
    headingCache.set(key, headings)
  }
  return headings
}

/** The headings of a document of "Yumdrake Docs/", with the ids Markdown gives them. */
function documentHeadings(doc: string): MarkdownHeading[] {
  const text = texts.get(doc)
  return text === undefined ? [] : headingsOfText(doc, text)
}

/** The title of a guide: its first "#" heading. A file without one shows its file name, so it is still findable. */
export function guideTitle(file: string, source: string): string {
  return markdownHeadings(source).find((heading) => heading.level === 1)?.text ?? file
}

export interface GuideDoc extends GuideEntry {
  slug: string
  title: string
  source: string
  headings: MarkdownHeading[]
}

export const guideDocs: GuideDoc[] = guides.flatMap((entry) => {
  const doc = `how-to/${entry.file}`
  const source = texts.get(doc)
  if (source === undefined) return []
  return [{ ...entry, slug: entry.file.replace(/\.md$/, ''), title: guideTitle(entry.file, source), source, headings: documentHeadings(doc) }]
})

const guidesBySlug = new Map(guideDocs.map((guide) => [guide.slug, guide]))

export function guideBySlug(slug: string | undefined): GuideDoc | undefined {
  return slug === undefined ? undefined : guidesBySlug.get(slug)
}

export interface ReferenceSection {
  doc: string
  heading: string
  /** The id of the heading in its own document, for a link to the same section. */
  id: string
  source: string
}

export interface ReferenceDoc extends ReferenceEntry {
  sections: ReferenceSection[]
  /** The text of every section, for search. */
  text: string
}

export const referenceDocs: ReferenceDoc[] = reference.map((entry) => {
  const sections = entry.sources.flatMap((source): ReferenceSection[] => {
    const text = texts.get(source.doc)
    if (text === undefined) return []
    const nth = source.nth ?? 0
    const body = markdownSection(text, source.heading, nth)
    const id = documentHeadings(source.doc).filter((heading) => heading.text === source.heading)[nth]?.id
    return body === undefined || id === undefined ? [] : [{ doc: source.doc, heading: source.heading, id, source: body }]
  })
  return { ...entry, sections, text: sections.map((section) => section.source).join('\n') }
})

const referenceByIdMap = new Map(referenceDocs.map((entry) => [entry.id, entry]))

export function referenceById(id: string | undefined): ReferenceDoc | undefined {
  return id === undefined ? undefined : referenceByIdMap.get(id)
}

/** The fenced code blocks of a document: where a step or a block is really written. */
function fencedBlocks(source: string): string[] {
  const blocks: string[] = []
  let current: string[] | undefined
  for (const line of source.split('\n')) {
    if (/^```/.test(line)) {
      if (current) {
        blocks.push(current.join('\n'))
        current = undefined
      } else {
        current = []
      }
    } else if (current) {
      current.push(line)
    }
  }
  return blocks
}

const usedBySlug = new Map<string, ReferenceDoc[]>()
const usersById = new Map<string, GuideDoc[]>()
for (const guide of guideDocs) {
  const blocks = fencedBlocks(guide.source)
  const used = referenceDocs.filter((entry) => blocks.some((code) => entry.usedIn(code)))
  usedBySlug.set(guide.slug, used)
  for (const entry of used) usersById.set(entry.id, [...(usersById.get(entry.id) ?? []), guide])
}

/** The steps and blocks a guide's code blocks use, in the order of the reference. */
export function referenceUsedIn(slug: string): ReferenceDoc[] {
  return usedBySlug.get(slug) ?? []
}

/** The guides whose code blocks use a step or block, in catalog order. */
export function guidesUsing(id: string): GuideDoc[] {
  return usersById.get(id) ?? []
}

/** Resolves "a/../b" style paths; undefined when the path climbs out of the documentation folder. */
function resolvePath(fromDoc: string, path: string): string | undefined {
  const parts = fromDoc.split('/').slice(0, -1)
  for (const part of path.split('/')) {
    if (part === '' || part === '.') continue
    if (part === '..') {
      if (parts.length === 0) return undefined
      parts.pop()
    } else {
      parts.push(part)
    }
  }
  return parts.join('/')
}

/** The entry whose section starts at a heading, or else contains it as a sub-heading. */
function entryAtHeading(doc: string, id: string): ReferenceDoc | undefined {
  const own = referenceDocs.find((entry) => entry.sections.some((section) => section.doc === doc && section.id === id))
  if (own) return own
  const text = documentHeadings(doc).find((heading) => heading.id === id)?.text
  if (text === undefined) return undefined
  return referenceDocs.find((entry) =>
    entry.sections.some((section) => section.doc === doc && markdownHeadings(section.source).some((heading) => heading.text === text)),
  )
}

/**
 * Where a link written in a document goes inside the application, or undefined when it leads nowhere there:
 * a document that is not part of the application, or a heading that does not exist. `shownIds` are the heading
 * ids of the text on the screen, for a link to a heading that is already visible.
 */
export function resolveDocLink(fromDoc: string, href: string, shownIds: ReadonlySet<string> = new Set()): string | undefined {
  if (/^[a-z][a-z0-9+.-]*:/i.test(href)) return undefined
  const hash = href.indexOf('#')
  const path = hash < 0 ? href : href.slice(0, hash)
  let fragment = hash < 0 ? '' : href.slice(hash + 1)
  try {
    fragment = decodeURIComponent(fragment)
  } catch {
    // Not valid percent-encoding: it names no heading.
  }
  if (path === '' && fragment !== '' && shownIds.has(fragment)) return `#${fragment}`
  const target = path === '' ? fromDoc : resolvePath(fromDoc, path)
  if (target === undefined) return undefined
  const guide = /^how-to\/(.+)\.md$/.exec(target)?.[1]
  if (guide !== undefined) {
    const found = guideBySlug(guide)
    if (!found) return undefined
    if (fragment === '') return `/how-to/${guide}`
    return found.headings.some((heading) => heading.id === fragment) ? `/how-to/${guide}#${fragment}` : undefined
  }
  if (target === 'yaml-reference.md' && fragment !== '') {
    const entry = entryAtHeading(target, fragment)
    return entry ? `/reference/${entry.id}` : undefined
  }
  return undefined
}

const linkPattern = /\[[^\]]+\]\(([^)\s]+)\)/g

/** Relative links, in the text that is shown, that point at a guide or a YAML reference heading that does not exist. */
export function unresolvedLinks(): { doc: string; href: string }[] {
  const problems: { doc: string; href: string }[] = []
  const check = (doc: string, source: string, shown: ReadonlySet<string>) => {
    const text = source.replace(/```[\s\S]*?```/g, '').replace(/`[^`]*`/g, '')
    for (const match of text.matchAll(linkPattern)) {
      const href = match[1] ?? ''
      if (/^[a-z][a-z0-9+.-]*:/i.test(href)) continue
      const path = href.split('#')[0] ?? ''
      const target = path === '' ? doc : resolvePath(doc, path)
      if (target === undefined) continue
      const fragment = href.includes('#') ? href.slice(href.indexOf('#') + 1) : ''
      // A link to a guide must reach it, and a link to the reference must name a heading that exists. A heading
      // of the reference that is no entry's section has no screen of its own: it stays text, which is allowed.
      const broken = /^how-to\/.+\.md$/.test(target)
        ? resolveDocLink(doc, href, shown) === undefined
        : target === 'yaml-reference.md' && fragment !== '' && !documentHeadings(target).some((heading) => heading.id === fragment)
      if (broken) problems.push({ doc, href })
    }
  }
  for (const guide of guideDocs) check(`how-to/${guide.file}`, guide.source, new Set())
  for (const entry of referenceDocs) {
    for (const section of entry.sections) {
      check(section.doc, section.source, new Set(markdownHeadings(section.source).map((heading) => heading.id)))
    }
  }
  return problems
}
