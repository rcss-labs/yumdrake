import { useEffect, useMemo, useRef } from 'react'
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

  const sections = useMemo(() => sectionsOf(guide.headings, guide.slug === longGuide), [guide])
  const used = referenceUsedIn(guide.slug)
  const sameGroup = guideDocs.filter((other) => other.group === guide.group)
  const groupName = groups.find((group) => group.id === guide.group)?.name ?? ''
  const index = guideDocs.indexOf(guide)
  const previous = guideDocs[index - 1]
  const next = guideDocs[index + 1]
  const resolveLink = useMemo(() => (href: string) => resolveDocLink(`how-to/${guide.file}`, href), [guide])

  return (
    <div className="docs-page" ref={top}>
      <Crumbs>
        <Link to="/how-to">How-to</Link>
        <CrumbSeparator />
        <span>{groupName}</span>
        <CrumbSeparator />
        <span aria-current="page">{guide.title}</span>
      </Crumbs>
      <div className="docs-reader">
        <nav className="docs-side" aria-label="Guides in this group">
          <p className="docs-side-title">{groupName}</p>
          {sameGroup.map((other) => (
            <Link key={other.slug} className="docs-row docs-row-nav" to={`/how-to/${other.slug}`} aria-current={other === guide ? 'page' : undefined}>
              {other.title}
            </Link>
          ))}
          <Link className="docs-all" to="/how-to">
            All guides
          </Link>
        </nav>

        <article className="docs-article">
          {isRecent(guide.added) && <NewTag />}
          <Markdown source={guide.source} baseLevel={1} resolveLink={resolveLink} />
          <nav className="docs-pager" aria-label="Previous and next guide">
            {previous ? (
              <Link className="docs-pager-link" to={`/how-to/${previous.slug}`}>
                <span className="docs-pager-label">Previous</span>
                {previous.title}
              </Link>
            ) : (
              <span />
            )}
            {next && (
              <Link className="docs-pager-link docs-pager-next" to={`/how-to/${next.slug}`}>
                <span className="docs-pager-label">Next</span>
                {next.title}
              </Link>
            )}
          </nav>
        </article>

        <aside className="docs-aside">
          {sections.length > 0 && (
            <nav className="docs-toc" aria-label="On this page">
              <p className="docs-side-title">On this page</p>
              <ol>
                {sections.map(({ heading, children }) => (
                  <li key={heading.id}>
                    <a href={`#${heading.id}`}>{heading.text}</a>
                    {children.length > 0 && (
                      <ol>
                        {children.map((child) => (
                          <li key={child.id}>
                            <a href={`#${child.id}`}>{child.text}</a>
                          </li>
                        ))}
                      </ol>
                    )}
                  </li>
                ))}
              </ol>
            </nav>
          )}
          {used.length > 0 && (
            <nav className="docs-uses" aria-label="Steps and blocks in this guide">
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
