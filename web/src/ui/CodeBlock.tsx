import { useEffect, useState, type ComponentPropsWithoutRef } from 'react'
import { cx } from './classnames'
import './CodeBlock.css'

export interface CodeBlockProps extends ComponentPropsWithoutRef<'pre'> {
  // Accessible name of the scrollable region.
  label: string
}

const copiedForMs = 2000

export function CodeBlock({ label, className, children, ...rest }: CodeBlockProps) {
  const [copied, setCopied] = useState(false)
  useEffect(() => {
    if (!copied) return
    const timer = setTimeout(() => setCopied(false), copiedForMs)
    return () => clearTimeout(timer)
  }, [copied])

  // Only plain text can be copied; a block that holds other elements has no button.
  const text = typeof children === 'string' ? children : undefined
  async function copy() {
    if (text === undefined) return
    try {
      await navigator.clipboard.writeText(text)
      setCopied(true)
    } catch {
      // Copying can be refused (no permission, an insecure page); the text stays selectable.
    }
  }

  // A scrollable region must be focusable so keyboard users can scroll it.
  const block = (
    // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
    <pre className={cx('ui-code', className)} tabIndex={0} role="region" aria-label={label} {...rest}>
      <code>{children}</code>
    </pre>
  )
  if (text === undefined) return block
  return (
    <div className="ui-code-wrap">
      {block}
      <button type="button" className="ui-code-copy" onClick={() => void copy()}>
        {copied ? 'Copied' : 'Copy'}
      </button>
    </div>
  )
}
