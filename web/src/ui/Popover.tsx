import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { cx } from './classnames'
import './FilterBar.css'

const EDGE_PX = 8
const GAP_PX = 6
const FOCUSABLE = 'input, button, select, textarea, a[href], [tabindex]:not([tabindex="-1"])'

/** The controls Tab stops at: a group of radios is one stop, its checked radio (else its first). */
function tabStops(controls: HTMLElement[]): HTMLElement[] {
  return controls.filter((control) => {
    if (!(control instanceof HTMLInputElement) || control.type !== 'radio' || control.name === '') return true
    const group = controls.filter((other): other is HTMLInputElement => other instanceof HTMLInputElement && other.type === 'radio' && other.name === control.name)
    return (group.find((radio) => radio.checked) ?? group[0]) === control
  })
}

export interface PopoverProps {
  /** Accessible name of the opened menu, also its heading. */
  title: string
  /** Accessible name of the button, when its text alone does not say enough. */
  label?: string
  trigger: ReactNode
  className?: string
  children: ReactNode
}

/** A button that opens a small dialog under itself. Escape, a click elsewhere, or Tab past its last control (Shift+Tab before its first) closes it and returns to the button. */
export function Popover({ title, label, trigger, className, children }: PopoverProps) {
  // Where the menu is mounted while it is open. Inside a modal <dialog> it must stay in the dialog's top layer.
  const [host, setHost] = useState<Element | null>(null)
  const open = host !== null
  const [place, setPlace] = useState<{ top: number; left: number } | null>(null)
  const buttonRef = useRef<HTMLButtonElement>(null)
  const menuRef = useRef<HTMLDivElement>(null)

  // In a portal with a fixed place, so that cards and scrolling tables cannot clip it.
  useLayoutEffect(() => {
    if (!open) return
    const update = () => {
      const box = buttonRef.current?.getBoundingClientRect()
      const menu = menuRef.current?.getBoundingClientRect()
      if (!box || !menu) return
      const below = box.bottom + GAP_PX
      const fitsBelow = below + menu.height <= window.innerHeight - EDGE_PX
      const top = fitsBelow ? below : Math.max(EDGE_PX, box.top - GAP_PX - menu.height)
      setPlace({ top, left: Math.max(EDGE_PX, Math.min(box.left, window.innerWidth - menu.width - EDGE_PX)) })
    }
    update()
    // A menu that grows or shrinks (a shorter list after a search) may no longer fit where it was put.
    const observer = typeof ResizeObserver === 'undefined' || !menuRef.current ? null : new ResizeObserver(update)
    if (menuRef.current) observer?.observe(menuRef.current)
    window.addEventListener('resize', update)
    window.addEventListener('scroll', update, true)
    return () => {
      observer?.disconnect()
      window.removeEventListener('resize', update)
      window.removeEventListener('scroll', update, true)
    }
  }, [open])

  useEffect(() => {
    if (!open) return
    menuRef.current?.querySelector<HTMLElement>('input, button')?.focus()
    const outside = (event: MouseEvent | FocusEvent) => {
      const target = event.target as Node
      if (!buttonRef.current?.contains(target) && !menuRef.current?.contains(target)) setHost(null)
    }
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Tab') {
        // The menu sits at the end of the page, so Tab past its edge would leave the screen: close it and go back to the button.
        const controls = tabStops([...(menuRef.current?.querySelectorAll<HTMLElement>(FOCUSABLE) ?? [])].filter((control) => !control.hasAttribute('disabled')))
        const edge = event.shiftKey ? controls[0] : controls.at(-1)
        if (menuRef.current?.contains(document.activeElement) && (controls.length === 0 || document.activeElement === edge)) {
          event.preventDefault()
          setHost(null)
          buttonRef.current?.focus()
        }
        return
      }
      if (event.key !== 'Escape') return
      event.preventDefault()
      event.stopPropagation()
      setHost(null)
      buttonRef.current?.focus()
    }
    document.addEventListener('mousedown', outside)
    document.addEventListener('focusin', outside)
    document.addEventListener('keydown', onKey, true)
    return () => {
      document.removeEventListener('mousedown', outside)
      document.removeEventListener('focusin', outside)
      document.removeEventListener('keydown', onKey, true)
    }
  }, [open])

  return (
    <>
      <button ref={buttonRef} type="button" aria-label={label} aria-haspopup="dialog" aria-expanded={open} className={cx('ui-filter-btn', className)} onClick={(event) => setHost(open ? null : (event.currentTarget.closest('dialog') ?? document.body))}>
        {trigger}
      </button>
      {host &&
        createPortal(
          <div
            ref={menuRef}
            role="dialog"
            aria-label={title}
            className="ui-pop"
            style={place ?? { top: 0, left: 0 }}
          >
            <div className="ui-pop-title">{title}</div>
            {children}
          </div>,
          host,
        )}
    </>
  )
}
