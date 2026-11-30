import './Logo.css'

// The Yumdrake mark: three dots in a row. Decorative, since the name always sits beside it.
export function Logo() {
  return (
    <span className="ui-logo" aria-hidden="true">
      <span />
      <span />
      <span />
    </span>
  )
}
