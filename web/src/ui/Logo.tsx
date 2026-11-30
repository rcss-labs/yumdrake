import './Logo.css'

// The Yumdrake mark: a process of three steps joined by a thin line, two done (filled) and the last still open.
// Decorative, since the name always sits beside it.
export function Logo() {
  return (
    <svg className="ui-logo" viewBox="0 0 30 8" width="30" height="8" aria-hidden="true">
      <path d="M7 4H12M18 4H23" />
      <circle cx="4" cy="4" r="3" />
      <circle cx="15" cy="4" r="3" />
      <circle className="ui-logo-open" cx="26" cy="4" r="2.5" />
    </svg>
  )
}
