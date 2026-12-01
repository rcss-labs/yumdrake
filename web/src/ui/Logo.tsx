import markUrl from '../assets/logo-mark.png'
import wordmarkUrl from '../assets/logo-wordmark.png'
import './Logo.css'

// The Yumdrake mark: three connected dots, a process of steps. Decorative, since the name always sits beside it.
export function Logo() {
  return <img className="ui-logo" src={markUrl} alt="" width="32" height="8" />
}

// The mark above the name, for the sign-in pages. The name stays in the text for screen readers and search.
export function Wordmark() {
  return (
    <>
      <img className="ui-wordmark" src={wordmarkUrl} alt="" width="213" height="80" />
      <span className="ui-logo-name">Yumdrake</span>
    </>
  )
}
