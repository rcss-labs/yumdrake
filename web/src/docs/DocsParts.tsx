import { useEffect, type ReactNode } from 'react'
import { Link } from 'react-router-dom'
import { Card, PageHeader } from '../ui'
import './docs.css'

/** The tag of a guide or entry added within the last 45 days. */
export function NewTag() {
  return <span className="docs-new">New</span>
}

export function Crumbs({ children }: { children: ReactNode }) {
  return (
    <nav className="ui-crumbs docs-crumbs" aria-label="Breadcrumb">
      {children}
    </nav>
  )
}

export function CrumbSeparator() {
  return <span aria-hidden="true">/</span>
}

/** The application's not-found state, kept inside the How-to or Steps and blocks screen. */
export function DocsNotFound({ title, lead, backTo, backLabel }: { title: string; lead: string; backTo: string; backLabel: string }) {
  return (
    <>
      <PageHeader title={title} lead={lead} />
      <Card>
        <Link to={backTo}>{backLabel}</Link>
      </Card>
    </>
  )
}

/** "/" moves focus to the search box, unless a field already has it. */
export function useSlashFocus(inputId: string) {
  useEffect(() => {
    function onKeyDown(event: KeyboardEvent) {
      if (event.key !== '/' || event.ctrlKey || event.metaKey || event.altKey) return
      const target = event.target
      if (target instanceof HTMLElement && (target.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(target.tagName))) return
      const input = document.getElementById(inputId)
      if (!input) return
      event.preventDefault()
      input.focus()
    }
    document.addEventListener('keydown', onKeyDown)
    return () => document.removeEventListener('keydown', onKeyDown)
  }, [inputId])
}

/** Scrolls to the heading a "#heading" address names, once it exists; an address that names none does nothing. */
export function scrollToHash(hash: string) {
  if (hash.length <= 1) return
  let id = hash.slice(1)
  try {
    id = decodeURIComponent(id)
  } catch {
    // A hand-typed address may not be valid percent-encoding; it then names no heading.
  }
  document.getElementById(id)?.scrollIntoView?.()
}
