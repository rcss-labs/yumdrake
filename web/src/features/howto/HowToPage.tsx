import { useEffect } from 'react'
import { useLocation } from 'react-router-dom'
import { PageHeader } from '../../ui'
import { Markdown, markdownHeadings, type MarkdownHeading } from '../../ui/Markdown'
// The guide lives in the documentation folder, which is the only copy; the build reads it as text.
import guide from '../../../../Yumdrake Docs/how-to/write-the-yaml-files.md?raw'
import './howto.css'

const headings = markdownHeadings(guide)

interface Section {
  heading: MarkdownHeading
  children: MarkdownHeading[]
}

// "##" headings, each with the "###" headings under it.
function sectionsOf(all: MarkdownHeading[]): Section[] {
  const sections: Section[] = []
  for (const heading of all) {
    if (heading.level === 2) sections.push({ heading, children: [] })
    else if (heading.level === 3) sections[sections.length - 1]?.children.push(heading)
  }
  return sections
}

const sections = sectionsOf(headings)

/** Opening the page with a #heading address scrolls there once the heading exists. */
function useScrollToHash() {
  const { hash } = useLocation()
  useEffect(() => {
    if (hash.length <= 1) return
    let id = hash.slice(1)
    try {
      id = decodeURIComponent(id)
    } catch {
      // A hand-typed address may not be valid percent-encoding; it then names no heading.
    }
    document.getElementById(id)?.scrollIntoView?.()
  }, [hash])
}

export function HowToPage() {
  useScrollToHash()
  return (
    <>
      <PageHeader title="How-To use Yumdrake" />
      <div className="howto">
        <nav className="howto-toc" aria-label="On this page">
          <p className="howto-toc-title">On this page</p>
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
        <article className="howto-article">
          <Markdown source={guide} baseLevel={2} />
        </article>
      </div>
    </>
  )
}
