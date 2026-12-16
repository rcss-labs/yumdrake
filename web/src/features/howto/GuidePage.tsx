import { useEffect, useId, useMemo, useRef, useState } from 'react'
import { Link, useLocation, useParams } from 'react-router-dom'
import { groups, isRecent } from '../../docs/catalog'
import { guideBySlug, guideDocs, referenceUsedIn, resolveDocLink, type GuideDoc } from '../../docs/documents'
import { Crumbs, CrumbSeparator, DocsNotFound, NewTag, scrollToHash } from '../../docs/DocsParts'
import { Markdown, type MarkdownHeading } from '../../ui/Markdown'
import './howto.css'

interface Section {
  heading: MarkdownHeading
  children: MarkdownHeading[]
}

// "##" headings, each with the "###" headings under it; only the long YAML guide lists the latter.
function sectionsOf(headings: MarkdownHeading[], withChildren: boolean): Section[] {
  const sections: Section[] = []
  for (const heading of headings) {
    if (heading.level === 2) sections.push({ heading, children: [] })
    else if (heading.level === 3 && withChildren) sections[sections.length - 1]?.children.push(heading)
  }
  return sections
}

const longGuide = 'write-the-yaml-files'

/** The text of a guide without its first-level heading: the page shows the title itself, with the summary as its lead. */
function withoutTitle(source: string): string {
  return source.replace(/^\s*#\s+.*(\r?\n|$)/, '')
}

function TocList({ sections, activeId, onPick }: { sections: Section[]; activeId: string | undefined; onPick?: () => void }) {
  const link = (heading: MarkdownHeading) => (
    <a href={`#${heading.id}`} aria-current={heading.id === activeId ? 'location' : undefined} onClick={onPick}>
      {heading.text}
    </a>
  )
  return (
    <ol className="dg-toc">
      {sections.map(({ heading, children }) => (
        <li key={heading.id}>
          {link(heading)}
          {children.length > 0 && (
            <ol>
              {children.map((child) => (
                <li key={child.id}>{link(child)}</li>
              ))}
            </ol>
          )}
        </li>
      ))}
    </ol>
  )
}

/** The heading that is nearest above the top of the window, kept up to date while the page scrolls. */
function useActiveHeading(ids: string[], key: string): string | undefined {
  const [active, setActive] = useState<{ key: string; id: string }>()
  useEffect(() => {
    if (typeof IntersectionObserver === 'undefined' || ids.length === 0) return
    const visible = new Set<string>()
    const observer = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) {
          if (entry.isIntersecting) visible.add(entry.target.id)
          else visible.delete(entry.target.id)
        }
        const first = ids.find((id) => visible.has(id))
        if (first) setActive({ key, id: first })
      },
      { rootMargin: '0px 0px -70% 0px' },
    )
    for (const id of ids) {
      const element = document.getElementById(id)
      if (element) observer.observe(element)
    }
    return () => observer.disconnect()
  }, [ids, key])
  // Before any heading has been reached, the first section is the current one.
  return active?.key === key ? active.id : ids[0]
}

function Reader({ guide }: { guide: GuideDoc }) {
  const { hash } = useLocation()
  const top = useRef<HTMLDivElement>(null)
  const opened = useRef(guide.slug)

  // A heading address scrolls to its heading; another guide opens at its top.
  useEffect(() => {
    if (hash.length > 1) {
      scrollToHash(hash)
    } else if (opened.current !== guide.slug) {
      top.current?.scrollIntoView?.()
    }
    opened.current = guide.slug
  }, [hash, guide.slug])

  const [groupOpen, setGroupOpen] = useState(false)
  const [tocOpen, setTocOpen] = useState(false)
  const groupListId = useId()
  const tocListId = useId()
  const sections = useMemo(() => sectionsOf(guide.headings, guide.slug === longGuide), [guide])
  const headingIds = useMemo(() => sections.flatMap(({ heading, children }) => [heading.id, ...children.map((child) => child.id)]), [sections])
  const activeId = useActiveHeading(headingIds, guide.slug)
  const body = useMemo(() => withoutTitle(guide.source), [guide])
  const used = referenceUsedIn(guide.slug)
  const sameGroup = guideDocs.filter((other) => other.group === guide.group)
  const groupName = groups.find((group) => group.id === guide.group)?.name ?? ''
  const index = guideDocs.indexOf(guide)
  const previous = guideDocs[index - 1]
  const next = guideDocs[index + 1]
  const resolveLink = useMemo(() => (href: string) => resolveDocLink(`how-to/${guide.file}`, href), [guide])

  const groupLabel = `${groupName} \u00b7 ${sameGroup.length} ${sameGroup.length === 1 ? 'guide' : 'guides'}`

  return (
    <div className="docs-page" ref={top}>
      <div className="docs-wrap">
        <Crumbs>
          <Link to="/how-to">How-to</Link>
          <CrumbSeparator />
          <Link to={`/how-to?group=${guide.group}`}>{groupName}</Link>
          <CrumbSeparator />
          <span aria-current="page">{guide.title}</span>
        </Crumbs>
        <div className="dg-reader">
          <div>
            <button type="button" className="dg-toggle" aria-expanded={groupOpen} aria-controls={groupListId} onClick={() => setGroupOpen(!groupOpen)}>
              <span>{groupLabel}</span>
              <span aria-hidden="true">{groupOpen ? '\u25B4' : '\u25BE'}</span>
            </button>
            <nav id={groupListId} className="dg-gnav" data-open={groupOpen} aria-label="Guides in this group">
              <p className="dg-gnav-title">{groupName}</p>
              {sameGroup.map((other) => (
                <Link key={other.slug} className="dg-gitem" to={`/how-to/${other.slug}`} aria-current={other === guide ? 'page' : undefined}>
                  {other.title}
                </Link>
              ))}
              <Link className="dg-gitem dg-all" to="/how-to">
                All guides
              </Link>
            </nav>
          </div>

          <article className="dg-article docs-prose">
            {isRecent(guide.added) && (
              <div className="dg-new">
                <NewTag />
              </div>
            )}
            <h1>{guide.title}</h1>
            <p className="dg-lead">{guide.summary}</p>
            {sections.length > 0 && (
              <div className="dg-tocinline">
                <button type="button" className="dg-tocbutton" aria-expanded={tocOpen} aria-controls={tocListId} onClick={() => setTocOpen(!tocOpen)}>
                  <span>On this page</span>
                  <span aria-hidden="true">{tocOpen ? '\u25B4' : '\u25BE'}</span>
                </button>
                <div id={tocListId}>{tocOpen && <TocList sections={sections} activeId={activeId} onPick={() => setTocOpen(false)} />}</div>
              </div>
            )}
            <Markdown source={body} baseLevel={1} resolveLink={resolveLink} />
            <nav className="dg-pager" aria-label="Previous and next guide">
              {previous && (
                <Link className="dg-pg" to={`/how-to/${previous.slug}`}>
                  <span className="dg-pg-label">Previous</span>
                  {previous.title}
                </Link>
              )}
              {next && (
                <Link className="dg-pg dg-pg-next" to={`/how-to/${next.slug}`}>
                  <span className="dg-pg-label">Next</span>
                  {next.title}
                </Link>
              )}
            </nav>
          </article>

          <aside className="dg-aside">
            {sections.length > 0 && (
              <nav aria-label="On this page">
                <p className="docs-side-title">On this page</p>
                <TocList sections={sections} activeId={activeId} />
              </nav>
            )}
            {used.length > 0 && (
              <nav aria-label="Steps and blocks in this guide">
                <p className="docs-side-title">Steps and blocks in this guide</p>
                <div className="docs-chiplist">
                  {used.map((entry) => (
                    <Link key={entry.id} className="docs-idchip" to={`/reference/${entry.id}`}>
                      {entry.id}
                    </Link>
                  ))}
                </div>
              </nav>
            )}
          </aside>
        </div>
      </div>
    </div>
  )
}

/** One guide, read in the application. */
export function GuidePage() {
  const { guide: slug } = useParams()
  const guide = guideBySlug(slug)
  if (!guide) {
    return (
      <DocsNotFound
        title="Guide not found"
        lead={`There is no guide called "${slug ?? ''}".`}
        backTo="/how-to"
        backLabel="All guides"
      />
    )
  }
  return <Reader guide={guide} />
}
