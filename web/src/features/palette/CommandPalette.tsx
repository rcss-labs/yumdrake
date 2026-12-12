import { useEffect, useId, useMemo, useRef, useState } from 'react'
import type { KeyboardEvent } from 'react'
import { useNavigate } from 'react-router-dom'
import { api, errorMessage } from '../../api/client'
import type { PaletteAskResponse, PaletteMatch } from '../../api/types'
import { useMe } from '../../auth/session'
import { RUN_PREFILL_STATE } from '../jobs/runPrefill'
import { useAssistant } from '../assistant/context'
import { fillOffReason, looksLikeWords, matchSummary, prefillOf, runFormPath } from './fill'
import { loadRecent, rememberRecent } from './recent'
import { searchItems } from './search'
import { usePaletteItems } from './usePaletteItems'
import { P, type PaletteItem } from './types'
import './palette.css'

export interface CommandPaletteProps {
  open: boolean
  onClose(): void
}

/**
 * The command palette: a modal native <dialog> holding a search box and its results (the ARIA combobox with a
 * listbox pattern; focus stays in the input and aria-activedescendant names the highlighted option).
 * Nothing is mounted while closed, so every opening starts with an empty query and a fresh recent list.
 */
export function CommandPalette({ open, onClose }: CommandPaletteProps) {
  if (!open) return null
  return <PaletteDialog onClose={onClose} />
}

/** Where the plain-words ask stands; any typing returns it to idle. */
type Ask =
  | { phase: 'idle' }
  | { phase: 'asking' }
  | { phase: 'choose'; matches: PaletteMatch[]; text: string }
  | { phase: 'message'; text: string }

function PaletteDialog({ onClose }: { onClose(): void }) {
  const me = useMe()
  const navigate = useNavigate()
  const assistant = useAssistant()
  const allItems = usePaletteItems()
  const dialogRef = useRef<HTMLDialogElement>(null)
  const inputRef = useRef<HTMLInputElement>(null)
  const listId = useId()
  const optionId = (index: number) => `${listId}-option-${index}`
  const [query, setQuery] = useState('')
  const [active, setActive] = useState(0)
  const [recentIds] = useState(() => loadRecent(me.id))
  // Escape arrives as a key press and then as the native cancel event; only the first one counts.
  const escapeSeen = useRef(false)

  const [ask, setAsk] = useState<Ask>({ phase: 'idle' })
  // Each ask gets a number; an answer that arrives after typing, another ask or closing is ignored.
  const askToken = useRef(0)
  useEffect(
    () => () => {
      askToken.current += 1
    },
    [],
  )

  const words = looksLikeWords(query)
  const offReason = words ? fillOffReason(assistant.status, assistant.visible) : null
  const fillOn = words && offReason === null
  const choosing = ask.phase === 'choose'
  const results = useMemo(() => {
    if (ask.phase === 'choose') {
      return ask.matches.map((match, index): PaletteItem => ({
        id: `match:${index}:${match.job_id}:${match.environment}`,
        kind: 'action',
        title: `${match.job_title} in ${match.environment}`,
        subtitle: matchSummary(match),
        target: { kind: 'match', match, text: ask.text },
      }))
    }
    const found = searchItems(allItems, query, recentIds)
    if (!fillOn) return found
    const text = query.trim()
    return [...found, { id: 'fill:', kind: 'action', title: P.fillTitle(text), target: { kind: 'fill', text } } satisfies PaletteItem]
  }, [allItems, query, recentIds, fillOn, ask])
  const activeIndex = Math.min(active, Math.max(results.length - 1, 0))

  useEffect(() => {
    const dialog = dialogRef.current
    if (!dialog) return undefined
    const before = document.activeElement instanceof HTMLElement ? document.activeElement : null
    dialog.showModal()
    inputRef.current?.focus()
    return () => {
      dialog.close()
      before?.focus()
    }
  }, [])

  useEffect(() => {
    const option = document.getElementById(optionId(activeIndex))
    // jsdom has no scrollIntoView.
    if (typeof option?.scrollIntoView === 'function') option.scrollIntoView({ block: 'nearest' })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activeIndex, results])

  function openRunForm(match: PaletteMatch, text: string) {
    onClose()
    void navigate(runFormPath(match), { state: { [RUN_PREFILL_STATE]: prefillOf(match, text) } })
  }

  // Only reads the words and navigates afterwards: no request here ever starts a run.
  async function askWords(text: string) {
    const token = ++askToken.current
    setAsk({ phase: 'asking' })
    try {
      const answer = await api<PaletteAskResponse>('POST', '/api/v1/assistant/palette', { text })
      if (token !== askToken.current) return
      const first = answer.matches[0]
      if (answer.outcome === 'fill' && first) {
        openRunForm(first, text)
      } else if (answer.outcome === 'choose' && answer.matches.length > 0) {
        setAsk({ phase: 'choose', matches: answer.matches, text })
        setActive(0)
      } else {
        setAsk({ phase: 'message', text: answer.message })
      }
    } catch (error) {
      if (token !== askToken.current) return
      setAsk({ phase: 'message', text: errorMessage(error) })
    }
  }

  function choose(item: PaletteItem) {
    if (item.target.kind === 'fill') {
      if (ask.phase !== 'asking') void askWords(item.target.text)
      return
    }
    if (item.target.kind === 'match') {
      openRunForm(item.target.match, item.target.text)
      return
    }
    rememberRecent(me.id, item.id)
    onClose()
    if (item.target.kind === 'navigate') {
      void navigate(item.target.to)
    } else {
      assistant.open({ task: 'ask', context: { page: 'other' } })
    }
  }

  function close() {
    onClose()
  }

  function onKeyDown(event: KeyboardEvent<HTMLDialogElement>) {
    if (event.nativeEvent.isComposing) return
    const last = results.length - 1
    switch (event.key) {
      case 'Escape':
        event.preventDefault()
        escapeSeen.current = true
        setTimeout(() => {
          escapeSeen.current = false
        }, 0)
        close()
        break
      case 'ArrowDown':
        event.preventDefault()
        if (results.length > 0) setActive(activeIndex >= last ? 0 : activeIndex + 1)
        break
      case 'ArrowUp':
        event.preventDefault()
        if (results.length > 0) setActive(activeIndex <= 0 ? last : activeIndex - 1)
        break
      case 'Home':
        event.preventDefault()
        setActive(0)
        break
      case 'End':
        event.preventDefault()
        if (results.length > 0) setActive(last)
        break
      case 'Enter': {
        event.preventDefault()
        const item = results[activeIndex]
        if (item) choose(item)
        break
      }
      case 'Tab':
        // The input is the only stop; keep focus there instead of leaving the dialog.
        event.preventDefault()
        break
      default:
    }
  }

  const hasResults = results.length > 0
  let statusText = ''
  if (ask.phase === 'asking') statusText = P.asking
  else if (ask.phase === 'choose') statusText = P.chooseHeading
  else if (ask.phase === 'message') statusText = ask.text
  else if (!hasResults) statusText = P.noMatches(query)

  return (
    // The dialog element handles the keys itself; the click closes only when it lands on the backdrop.
    // eslint-disable-next-line jsx-a11y/no-noninteractive-element-interactions
    <dialog
      ref={dialogRef}
      className="palette"
      aria-label={P.dialogLabel}
      onKeyDown={onKeyDown}
      onCancel={(event) => {
        // Keep the native close from happening: React decides by `open`.
        event.preventDefault()
        if (!escapeSeen.current) close()
      }}
      onClick={(event) => {
        if (event.target !== event.currentTarget) return
        const box = event.currentTarget.getBoundingClientRect()
        const outside = event.clientX < box.left || event.clientX > box.right || event.clientY < box.top || event.clientY > box.bottom
        if (outside) close()
      }}
    >
      <input
        ref={inputRef}
        className="palette-input"
        type="text"
        role="combobox"
        aria-label={P.inputLabel}
        aria-expanded={hasResults}
        aria-controls={listId}
        aria-autocomplete="list"
        aria-activedescendant={hasResults ? optionId(activeIndex) : undefined}
        autoComplete="off"
        spellCheck={false}
        value={query}
        onChange={(event) => {
          askToken.current += 1
          setAsk({ phase: 'idle' })
          setQuery(event.target.value)
          setActive(0)
        }}
      />
      <ul
        // eslint-disable-next-line jsx-a11y/no-noninteractive-element-to-interactive-role
        role="listbox"
        id={listId}
        aria-label={P.listLabel}
        className="palette-list"
      >
        {results.map((item, index) => (
          // Keyboard use goes through the input (aria-activedescendant); the click is the pointer's way in.
          // eslint-disable-next-line jsx-a11y/click-events-have-key-events
          <li
            key={item.id}
            id={optionId(index)}
            // eslint-disable-next-line jsx-a11y/no-noninteractive-element-to-interactive-role
            role="option"
            aria-selected={index === activeIndex}
            className="palette-option"
            onMouseDown={(event) => event.preventDefault()}
            onClick={() => choose(item)}
          >
            <span className="palette-title">{item.title}</span>
            {item.subtitle && <span className="palette-subtitle">{item.subtitle}</span>}
            <span className="palette-tag">{!choosing && recentIds.includes(item.id) ? P.recentTag : P.kindTag[item.kind]}</span>
          </li>
        ))}
      </ul>
      {/* Always mounted, so a screen reader announces the text when it appears; styled only when it has text. */}
      <p role="status" className={statusText ? 'palette-empty' : undefined}>
        {statusText}
      </p>
      {offReason && <p className="palette-note">{P.fillOff(offReason)}</p>}
    </dialog>
  )
}
