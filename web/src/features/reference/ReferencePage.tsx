import { useEffect, useMemo, useRef } from 'react'
import { Link, useLocation, useParams, useSearchParams } from 'react-router-dom'
import { isRecent } from '../../docs/catalog'
import { guideBySlug, guidesUsing, referenceById, referenceDocs, resolveDocLink, type ReferenceDoc, type ReferenceSection } from '../../docs/documents'
import { DocsNotFound, NewTag, useSlashFocus } from '../../docs/DocsParts'
import { searchReference } from '../../docs/search'
import { Button, SearchBox } from '../../ui'
import { Markdown, markdownHeadings } from '../../ui/Markdown'
import './reference.css'

const filterBoxId = 'reference-filter'
const entryHeadingId = 'ref-entry-id'

function plural(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`
}

/** The categories in order of first appearance, each with its entries. */
function byCategory(entries: ReferenceDoc[]): { name: string; entries: ReferenceDoc[] }[] {
  const categories: { name: string; entries: ReferenceDoc[] }[] = []
  for (const entry of entries) {
    const found = categories.find((category) => category.name === entry.category)
    if (found) found.entries.push(entry)
    else categories.push({ name: entry.category, entries: [entry] })
  }
  return categories
}

/** The same section in a full guide: the entry's own section when it lives in one, else the YAML guide's "Action: <id>". */
function guideSectionLink(entry: ReferenceDoc): string | undefined {
  const own = entry.sections.find((section) => section.doc.startsWith('how-to/'))
  if (own) return `/how-to/${own.doc.slice('how-to/'.length).replace(/\.md$/, '')}#${own.id}`
  const yamlGuide = guideBySlug('write-the-yaml-files')
  const action = yamlGuide?.headings.find((heading) => entry.kind === 'step' && heading.text === `Action: ${entry.id}`)
  return yamlGuide && action ? `/how-to/${yamlGuide.slug}#${action.id}` : undefined
}

function SectionText({ section, showName }: { section: ReferenceSection; showName: boolean }) {
  const shown = useMemo(() => new Set(markdownHeadings(section.source).map((heading) => heading.id)), [section])
  const resolveLink = useMemo(() => (href: string) => resolveDocLink(section.doc, href, shown), [section, shown])
  return (
    <section className="ref-section">
      {showName && <p className="ref-from">From the section "{section.heading}"</p>}
      <Markdown source={section.source} baseLevel={0} resolveLink={resolveLink} />
    </section>
  )
}

function Entry({ entry }: { entry: ReferenceDoc }) {
  const users = guidesUsing(entry.id)
  const fullGuide = guideSectionLink(entry)
  return (
    <article className="ref-entry" aria-labelledby={entryHeadingId}>
      <p className="ref-kind">
        <span className="ref-kind-tag">{entry.kind}</span>
        {isRecent(entry.added) && <NewTag />}
      </p>
      <h2 id={entryHeadingId} className="ref-id" tabIndex={-1}>
        {entry.id}
      </h2>
      <p className="ref-summary">{entry.summary}</p>
      {entry.sections.map((section) => (
        <SectionText key={`${section.doc}#${section.id}`} section={section} showName={entry.sections.length > 1} />
      ))}
      {users.length > 0 && (
        <nav className="ref-guides" aria-label="Guides that use it">
          <p className="docs-side-title">Guides that use it</p>
          {users.map((guide) => (
            <Link key={guide.slug} className="docs-row docs-row-link" to={`/how-to/${guide.slug}`}>
              {guide.title}
            </Link>
          ))}
        </nav>
      )}
      {fullGuide && (
        <Link className="ref-fulllink" to={fullGuide}>
          Read it in the guide
        </Link>
      )}
    </article>
  )
}

/** Every step action and every job, step and service block, with the documentation's own text for it. */
export function ReferencePage() {
  const { id } = useParams()
  const { search } = useLocation()
  const [params, setParams] = useSearchParams()
  useSlashFocus(filterBoxId)

  const text = params.get('q') ?? ''
  const filtering = text.trim() !== ''
  const hits = useMemo(() => (filtering ? new Set(searchReference(text).map((hit) => hit.entry.id)) : undefined), [filtering, text])
  const listed = hits ? referenceDocs.filter((entry) => hits.has(entry.id)) : referenceDocs
  const chosen = id === undefined ? referenceDocs[0] : referenceById(id)

  // At phone width the list stacks above the entry, so opening an entry would seem to do nothing: take the
  // keyboard and the view to the entry's heading. Not on the first load, which must not steal focus.
  const shownId = useRef(chosen?.id)
  useEffect(() => {
    if (!chosen || shownId.current === chosen.id) return
    shownId.current = chosen.id
    const heading = document.getElementById(entryHeadingId)
    heading?.focus()
    heading?.scrollIntoView?.()
  }, [chosen])

  if (!chosen) {
    return (
      <DocsNotFound
        title="Step or block not found"
        lead={`There is no step or block called "${id ?? ''}".`}
        backTo="/reference"
        backLabel="All steps and blocks"
      />
    )
  }

  function setText(value: string, replace: boolean) {
    const next = new URLSearchParams(params)
    if (value) next.set('q', value)
    else next.delete('q')
    setParams(next, { replace })
  }

  return (
    <div className="docs-page">
      <h1 className="docs-title">Steps and blocks</h1>
      <p className="docs-lead">Every step action and every job, step and service block of the YAML files, in the documentation's own words.</p>
      <SearchBox
        id={filterBoxId}
        className="docs-search"
        label="Filter steps and blocks"
        placeholder="Filter steps and blocks, for example: retry, cloudfront, run-job"
        value={text}
        onChange={(value) => setText(value, true)}
      />
      <p role="status" className="docs-status">
        {filtering ? `${plural(listed.length, 'step or block', 'steps and blocks')} match "${text.trim()}"` : ''}
      </p>
      <div className="docs-reader ref-layout">
        <nav className="docs-side ref-list" aria-label="Steps and blocks list">
          {listed.length === 0 ? (
            <div className="ref-none">
              <p>No step or block matches "{text.trim()}".</p>
              <Button onClick={() => setText('', false)}>Clear the filter</Button>
            </div>
          ) : (
            byCategory(listed).map((category) => (
              <div key={category.name} className="ref-category">
                <p className="docs-side-title">{category.name}</p>
                {category.entries.map((entry) => (
                  <Link
                    key={entry.id}
                    className="docs-row docs-row-nav ref-item"
                    to={`/reference/${entry.id}${search}`}
                    aria-current={entry.id === chosen.id ? 'page' : undefined}
                  >
                    <span>{entry.id}</span>
                    {isRecent(entry.added) && <NewTag />}
                  </Link>
                ))}
              </div>
            ))
          )}
        </nav>
        <Entry key={chosen.id} entry={chosen} />
      </div>
    </div>
  )
}
