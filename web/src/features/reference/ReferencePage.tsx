import { useEffect, useId, useMemo, useRef, useState } from 'react'
import { Link, useLocation, useParams, useSearchParams } from 'react-router-dom'
import { isRecent } from '../../docs/catalog'
import { guideBySlug, guidesUsing, referenceById, referenceDocs, resolveDocLink, type ReferenceDoc, type ReferenceSection } from '../../docs/documents'
import { DocsNotFound, NewTag, shortDate, useSlashFocus } from '../../docs/DocsParts'
import { searchReference } from '../../docs/search'
import { Button, SearchBox, SectionControls, applyListView, useListView, type ListField, type SectionChoice } from '../../ui'
import { Markdown, markdownHeadings } from '../../ui/Markdown'
import './reference.css'

const referenceFields: ListField<ReferenceDoc>[] = [
  { key: 'order', label: 'As in the docs', kind: 'order', sort: (entry) => referenceDocs.indexOf(entry) },
  { key: 'name', label: 'Name', sort: (entry) => entry.id },
  { key: 'kind', label: 'Kind', values: (entry) => entry.kind },
  { key: 'category', label: 'Category', values: (entry) => entry.category },
  { key: 'added', label: 'Added', kind: 'time', time: (entry) => entry.added, sort: (entry) => entry.added },
]
const docsOrder = { key: 'order', direction: 'asc' } as const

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
    <section className="dr-section">
      {showName && <p className="dr-from">From the section "{section.heading}"</p>}
      <Markdown source={section.source} baseLevel={0} resolveLink={resolveLink} />
    </section>
  )
}

function Entry({ entry }: { entry: ReferenceDoc }) {
  const users = guidesUsing(entry.id)
  const fullGuide = guideSectionLink(entry)
  return (
    <article className="dr-entry" aria-labelledby={entryHeadingId}>
      <div className="dr-main docs-prose">
        <p className="dr-kind">
          <span className="dr-kind-tag">{`${entry.kind} \u00b7 ${entry.category}`}</span>
          {isRecent(entry.added) && <NewTag />}
        </p>
        <h2 id={entryHeadingId} className="dr-id" tabIndex={-1}>
          {entry.id}
        </h2>
        <p className="dr-summary">{entry.summary}</p>
        {entry.sections.map((section) => (
          <SectionText key={`${section.doc}#${section.id}`} section={section} showName={entry.sections.length > 1} />
        ))}
        {fullGuide && (
          <Link className="dr-fulllink" to={fullGuide}>
            Read it in the guide
          </Link>
        )}
      </div>
      <aside className="dr-meta" aria-label="About this entry">
        <dl>
          <dt>Kind</dt>
          <dd>{entry.kind}</dd>
          <dt>Category</dt>
          <dd>{entry.category}</dd>
          <dt>Added</dt>
          <dd>{shortDate(entry.added, true)}</dd>
        </dl>
        {users.length > 0 && (
          <nav className="dr-uses" aria-label="Used in these guides">
            <p className="docs-side-title">Used in these guides</p>
            {users.map((guide) => (
              <Link key={guide.slug} to={`/how-to/${guide.slug}`}>
                {guide.title}
              </Link>
            ))}
          </nav>
        )}
      </aside>
    </article>
  )
}

/** Every step action and every job, step and service block, with the documentation's own text for it. */
export function ReferencePage() {
  const { id } = useParams()
  const { search } = useLocation()
  const [params, setParams] = useSearchParams()
  useSlashFocus(filterBoxId)
  const [listOpen, setListOpen] = useState(false)
  const listId = useId()
  const list = useListView({ fields: referenceFields, defaultSort: docsOrder })

  const text = params.get('q') ?? ''
  const filtering = text.trim() !== ''
  const hits = useMemo(() => (filtering ? new Set(searchReference(text).map((hit) => hit.entry.id)) : undefined), [filtering, text])
  const found = hits ? referenceDocs.filter((entry) => hits.has(entry.id)) : referenceDocs
  const listed = applyListView(found, referenceFields, { q: '', filters: list.view.filters, sort: list.view.sort })
  const choice: SectionChoice = { filters: list.view.filters, sort: list.view.sort }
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
      <div className="docs-wrap">
        <h1 className="docs-title">Steps and blocks</h1>
        <p className="docs-lead">Every step action and every job, step and service block of the YAML files, in the documentation's own words.</p>
        <div className="dr-grid">
          <div>
            <button type="button" className="dr-toggle" aria-expanded={listOpen} aria-controls={listId} onClick={() => setListOpen(!listOpen)}>
              <span>Browse {referenceDocs.length} steps and blocks</span>
              <span aria-hidden="true">{listOpen ? '\u25B4' : '\u25BE'}</span>
            </button>
            <div id={listId} className="dr-list" data-open={listOpen}>
              <SearchBox
                id={filterBoxId}
                className="docs-search dr-filter"
                label="Filter steps and blocks"
                placeholder="Filter, for example: retry"
                value={text}
                onChange={(value) => setText(value, true)}
              />
              <div className="dr-controls">
                <SectionControls
                  name="steps and blocks"
                  fields={referenceFields}
                  rows={found}
                  choice={choice}
                  onChange={(next) => list.setView({ q: list.view.q, filters: next?.filters ?? {}, sort: next?.sort ?? docsOrder })}
                />
              </div>
              <p role="status" className="docs-status">
                {filtering ? `${plural(listed.length, 'step or block', 'steps and blocks')} match "${text.trim()}"` : list.filtered ? plural(listed.length, 'step or block', 'steps and blocks') : ''}
              </p>
              <nav aria-label="Steps and blocks list">
                {listed.length === 0 ? (
                  <div className="dr-none">
                    <p>{filtering ? `No step or block matches "${text.trim()}".` : 'No step or block matches the filters.'}</p>
                    <Button onClick={() => (filtering ? setText('', false) : list.reset())}>Clear the filter</Button>
                  </div>
                ) : (
                  byCategory(listed).map((category) => (
                    <div key={category.name} className="dr-category">
                      <p className="dr-cathead">
                        <span>{category.name}</span>
                        <span className="dr-count">{category.entries.length}</span>
                      </p>
                      {category.entries.map((entry) => (
                        <Link
                          key={entry.id}
                          className="dr-item"
                          to={`/reference/${entry.id}${search}`}
                          aria-current={entry.id === chosen.id ? 'page' : undefined}
                          onClick={() => setListOpen(false)}
                        >
                          <span>{entry.id}</span>
                          {isRecent(entry.added) && <NewTag />}
                        </Link>
                      ))}
                    </div>
                  ))
                )}
              </nav>
            </div>
          </div>
          <Entry key={chosen.id} entry={chosen} />
        </div>
      </div>
    </div>
  )
}
