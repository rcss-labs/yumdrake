import {
  Children,
  Fragment,
  isValidElement,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ChangeEvent,
  type ComponentPropsWithoutRef,
  type KeyboardEvent,
  type ReactNode,
} from 'react'
import { createPortal } from 'react-dom'
import { cx } from './classnames'
import './controls.css'

export interface SelectProps extends Omit<ComponentPropsWithoutRef<'select'>, 'size'> {
  size?: 'md' | 'sm'
}

interface Choice {
  value: string
  label: string
  disabled: boolean
  className?: string
  title?: string
}

/** The props of the <option>, <optgroup> and Fragment children that readGroups reads. */
interface OptionProps {
  children?: ReactNode
  value?: unknown
  disabled?: boolean
  label?: string
  className?: string
  title?: string
}

interface Group {
  heading: string | null
  choices: Choice[]
}

function textOf(node: ReactNode): string {
  if (node === null || node === undefined || typeof node === 'boolean') return ''
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(textOf).join('')
  if (isValidElement<{ children?: ReactNode }>(node)) return textOf(node.props.children)
  return ''
}

// Reads the <option> and <optgroup> children the callers already write, so the public API stays a native select's.
function readGroups(children: ReactNode): Group[] {
  const groups: Group[] = []
  const loose: Choice[] = []
  const visit = (nodes: ReactNode, into: Choice[]) => {
    Children.forEach(nodes, (node) => {
      if (!isValidElement<OptionProps>(node)) return
      if (node.type === Fragment) {
        visit(node.props.children, into)
      } else if (node.type === 'optgroup') {
        const inner: Choice[] = []
        visit(node.props.children, inner)
        groups.push({ heading: node.props.label ?? '', choices: inner })
      } else if (node.type === 'option') {
        const label = textOf(node.props.children)
        into.push({
          value: node.props.value === undefined ? label : String(node.props.value),
          label,
          disabled: Boolean(node.props.disabled),
          className: node.props.className,
          title: node.props.title,
        })
      }
    })
  }
  visit(children, loose)
  // Keep loose options in document order relative to groups by splitting on first group is unnecessary for the
  // call sites (a placeholder option first, then groups), so loose options lead.
  return loose.length > 0 ? [{ heading: null, choices: loose }, ...groups] : groups
}

function highlight(label: string, query: string): ReactNode {
  if (!query) return label
  const at = label.toLowerCase().indexOf(query.toLowerCase())
  if (at < 0) return label
  return (
    <>
      {label.slice(0, at)}
      <mark>{label.slice(at, at + query.length)}</mark>
      {label.slice(at + query.length)}
    </>
  )
}

// What a native select's onChange handler receives, as far as the call sites read it.
function changeEvent(value: string, name: string | undefined): ChangeEvent<HTMLSelectElement> {
  const target = { value, name: name ?? '' }
  return { target, currentTarget: target, type: 'change' } as unknown as ChangeEvent<HTMLSelectElement>
}

interface Placement {
  top: number
  left: number
  width: number
}

/**
 * A searchable dropdown with a native select's props: <option> and <optgroup> children, value or defaultValue,
 * onChange reading event.target.value, name, disabled. Built as a WAI-ARIA combobox: the button opens a popup
 * holding a search box and a listbox; the search box keeps focus and points at the active option.
 */
export function Select({
  className,
  size = 'md',
  children,
  value,
  defaultValue,
  onChange,
  name,
  disabled,
  required,
  // eslint-disable-next-line @typescript-eslint/no-unused-vars -- a multiple select has no combobox form
  multiple,
  ...rest
}: SelectProps) {
  const groups = useMemo(() => readGroups(children), [children])
  const allChoices = useMemo(() => groups.flatMap((group) => group.choices), [groups])

  const [internal, setInternal] = useState(() =>
    defaultValue !== undefined ? String(defaultValue) : (allChoices[0]?.value ?? ''),
  )
  const current = value !== undefined ? String(value) : internal
  const selected = allChoices.find((choice) => choice.value === current)

  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [activeValue, setActiveValue] = useState<string | null>(null)
  const [placement, setPlacement] = useState<Placement | null>(null)
  // Inside a modal <dialog> the popup must stay in the dialog's top layer; elsewhere it goes to the body.
  const [portalTarget, setPortalTarget] = useState<Element | null>(null)

  const triggerRef = useRef<HTMLButtonElement>(null)
  const popupRef = useRef<HTMLDivElement>(null)
  const searchRef = useRef<HTMLInputElement>(null)
  const listboxId = useId()
  const optionId = (index: number) => `${listboxId}-option-${index}`

  const needle = query.trim().toLowerCase()
  const visible = useMemo(
    () =>
      groups
        .map((group) => ({
          ...group,
          choices: group.choices.filter((choice) => choice.label.toLowerCase().includes(needle)),
        }))
        .filter((group) => group.choices.length > 0),
    [groups, needle],
  )
  const flat = useMemo(() => visible.flatMap((group) => group.choices), [visible])
  const indexOfValue = useMemo(() => new Map(flat.map((choice, index) => [choice.value, index])), [flat])
  const activeIndex = flat.findIndex((choice) => choice.value === activeValue)

  const firstEnabled = (list: Choice[]) => list.find((choice) => !choice.disabled)?.value ?? null

  const show = (seed = '') => {
    if (disabled) return
    setQuery(seed)
    const seededMatches = allChoices.filter((choice) => choice.label.toLowerCase().includes(seed.trim().toLowerCase()))
    setActiveValue(
      seed === '' && selected && !selected.disabled ? selected.value : firstEnabled(seededMatches),
    )
    setPortalTarget(triggerRef.current?.closest('dialog') ?? document.body)
    setOpen(true)
  }

  const close = (returnFocus: boolean) => {
    setOpen(false)
    if (returnFocus) triggerRef.current?.focus()
  }

  const choose = (choice: Choice) => {
    if (choice.disabled) return
    if (value === undefined) setInternal(choice.value)
    if (choice.value !== current) onChange?.(changeEvent(choice.value, name))
    close(true)
  }

  const move = (step: 1 | -1) => {
    const enabled = flat.filter((choice) => !choice.disabled)
    if (enabled.length === 0) return
    const from = enabled.findIndex((choice) => choice.value === activeValue)
    const next = from < 0 ? (step === 1 ? 0 : enabled.length - 1) : (from + step + enabled.length) % enabled.length
    setActiveValue(enabled[next]?.value ?? null)
  }

  // Place the popup under the trigger (fixed, in a portal, so cards and tables cannot clip it) and keep it there.
  useLayoutEffect(() => {
    if (!open) return
    const place = () => {
      const box = triggerRef.current?.getBoundingClientRect()
      if (box) setPlacement({ top: box.bottom + 4, left: box.left, width: box.width })
    }
    place()
    window.addEventListener('resize', place)
    window.addEventListener('scroll', place, true)
    return () => {
      window.removeEventListener('resize', place)
      window.removeEventListener('scroll', place, true)
    }
  }, [open])

  // The popup mounts once it has a position, so focus the search box then.
  const popupShown = open && placement !== null
  useEffect(() => {
    if (popupShown) searchRef.current?.focus()
  }, [popupShown])

  useEffect(() => {
    if (!open) return
    const outside = (event: PointerEvent | MouseEvent) => {
      const target = event.target as Node
      if (!triggerRef.current?.contains(target) && !popupRef.current?.contains(target)) setOpen(false)
    }
    document.addEventListener('mousedown', outside)
    return () => document.removeEventListener('mousedown', outside)
  }, [open])

  useEffect(() => {
    if (open && activeIndex >= 0) {
      document.getElementById(optionId(activeIndex))?.scrollIntoView?.({ block: 'nearest' })
    }
    // optionId is derived from listboxId, which is stable.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, activeIndex])

  const onTriggerKey = (event: KeyboardEvent<HTMLButtonElement>) => {
    if (event.altKey && event.key === 'ArrowDown') {
      event.preventDefault()
      show()
    } else if (event.key === 'Enter' || event.key === ' ' || event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault()
      show()
    } else if (event.key.length === 1 && !event.ctrlKey && !event.metaKey && !event.altKey) {
      event.preventDefault()
      show(event.key)
    }
  }

  const onSearchKey = (event: KeyboardEvent<HTMLInputElement>) => {
    switch (event.key) {
      case 'ArrowDown':
        event.preventDefault()
        move(1)
        break
      case 'ArrowUp':
        event.preventDefault()
        move(-1)
        break
      case 'Home':
        event.preventDefault()
        setActiveValue(firstEnabled(flat))
        break
      case 'End':
        event.preventDefault()
        setActiveValue(firstEnabled([...flat].reverse()))
        break
      case 'Enter': {
        event.preventDefault()
        const choice = flat[activeIndex]
        if (choice) choose(choice)
        break
      }
      case 'Escape':
        event.preventDefault()
        event.stopPropagation()
        close(true)
        break
      case 'Tab':
        close(true)
        break
    }
  }

  return (
    <>
      <button
        type="button"
        {...(rest as ComponentPropsWithoutRef<'button'>)}
        ref={triggerRef}
        role="combobox"
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-controls={listboxId}
        aria-required={required || undefined}
        data-value={current}
        disabled={disabled}
        className={cx('ui-select', size === 'sm' && 'ui-select-sm', className)}
        onClick={() => (open ? close(false) : show())}
        onKeyDown={onTriggerKey}
      >
        <span className="ui-select-value">{selected?.label ?? ''}</span>
        <svg className="ui-select-chevron" viewBox="0 0 12 12" width="12" height="12" aria-hidden="true">
          <path d="M2.5 4.5 6 8l3.5-3.5" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
        </svg>
      </button>
      {name !== undefined && <input type="hidden" name={name} value={current} disabled={disabled} />}
      {open &&
        placement &&
        portalTarget &&
        createPortal(
          // eslint-disable-next-line jsx-a11y/no-static-element-interactions -- only keeps focus in the search box
          <div
            ref={popupRef}
            className="ui-select-popup"
            style={{ top: placement.top, left: placement.left, minWidth: placement.width }}
            onMouseDown={(event) => {
              // Keep focus in the search box when the pointer lands on the list.
              if (event.target !== searchRef.current) event.preventDefault()
            }}
          >
            <input
              ref={searchRef}
              type="text"
              role="searchbox"
              className="ui-select-search"
              placeholder="Search…"
              aria-label="Search options"
              aria-controls={listboxId}
              aria-activedescendant={activeIndex >= 0 ? optionId(activeIndex) : undefined}
              autoComplete="off"
              value={query}
              onChange={(event) => {
                const text = event.target.value
                setQuery(text)
                const lowered = text.trim().toLowerCase()
                setActiveValue(firstEnabled(allChoices.filter((choice) => choice.label.toLowerCase().includes(lowered))))
              }}
              onKeyDown={onSearchKey}
            />
            <div id={listboxId} role="listbox" aria-label="Options" className="ui-select-list">
              {flat.length === 0 && <div className="ui-select-empty">No matches</div>}
              {visible.map((group, groupIndex) => {
                const headingId = `${listboxId}-group-${groupIndex}`
                const rows = group.choices.map((choice) => {
                  const index = indexOfValue.get(choice.value) ?? -1
                  return (
                    // A listbox option is not focusable by design: the search box keeps focus and names the
                    // active option with aria-activedescendant, and the keyboard works from there.
                    // eslint-disable-next-line jsx-a11y/click-events-have-key-events, jsx-a11y/interactive-supports-focus
                    <div
                      key={choice.value}
                      id={optionId(index)}
                      role="option"
                      data-value={choice.value}
                      aria-selected={choice.value === current}
                      aria-disabled={choice.disabled || undefined}
                      title={choice.title}
                      className={cx(
                        'ui-select-option',
                        index === activeIndex && 'ui-select-option-active',
                        choice.disabled && 'ui-select-option-disabled',
                        choice.className,
                      )}
                      onMouseMove={() => !choice.disabled && setActiveValue(choice.value)}
                      onClick={() => choose(choice)}
                    >
                      {highlight(choice.label, query.trim())}
                    </div>
                  )
                })
                return group.heading === null ? (
                  <Fragment key="loose">{rows}</Fragment>
                ) : (
                  <div key={groupIndex} role="group" aria-labelledby={headingId}>
                    <div id={headingId} className="ui-select-heading">
                      {group.heading}
                    </div>
                    {rows}
                  </div>
                )
              })}
            </div>
          </div>,
          portalTarget,
        )}
    </>
  )
}
