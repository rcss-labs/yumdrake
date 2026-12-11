// The dark log panel. Scope, text filter and errors only are applied here, in the browser, over the lines
// useRunLive holds; nothing is copied into state. Log text is only ever a React text node.
import { memo, useDeferredValue, type MouseEvent, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { api } from '../../api/client'
import type { LogLine, LogPage, RunDetail, RunLive } from '../../api/types'
import { isFinalRunState } from '../../api/types'
import { S } from '../assistant/strings'
import { buildConsoleView, countDropped, LOG_PAGE_LIMIT, logPagePath, scopeTitle, type ConsoleRow } from './consoleModel'
import { fetchLogText, logFileName, saveText } from './downloadLog'
import type { ConsoleScope } from './scope'
import { MAX_LINES } from './useRunLive'
import './console.css'

/** How far from the bottom (px) still counts as "at the bottom". */
const BOTTOM_SLACK = 24

const pad = (value: number) => String(value).padStart(2, '0')

function clockTime(iso: string): string {
  const at = new Date(iso)
  return Number.isNaN(at.getTime()) ? '' : `${pad(at.getHours())}:${pad(at.getMinutes())}:${pad(at.getSeconds())}`
}

/** A line the assistant pointed at: where it is in a leg's log. */
export interface FocusLine {
  legId: number
  seq: number
}

/** Pages read to look for a focused line that is not held; a page is LOG_PAGE_LIMIT lines. */
const MAX_FOCUS_PAGES = 50

const ConsoleLineRow = memo(function ConsoleLineRow({ line, number, prefix, marked }: { line: LogLine; number: number; prefix: string; marked: boolean }) {
  return (
    <div
      className={`con-ln con-ln-${line.level}${marked ? ' con-ln-focus' : ''}`}
      aria-current={marked ? 'true' : undefined}
      data-leg={line.legId}
      data-seq={line.seq}
    >
      <span className="con-no">{number}</span>
      <span className="con-ts">{clockTime(line.at)}</span>
      <span className="con-tx">
        {prefix}
        {line.text}
      </span>
    </div>
  )
})

function ConsoleRowView({ row, focusLine }: { row: ConsoleRow; focusLine: FocusLine | undefined }) {
  if (row.kind === 'gap') {
    return <div className="con-gap">{`Lines ${row.fromSeq} to ${row.toSeq} of this ${row.ofStep ? 'step' : 'log'} are missing`}</div>
  }
  const marked = focusLine !== undefined && row.line.legId === focusLine.legId && row.line.seq === focusLine.seq
  return <ConsoleLineRow line={row.line} number={row.number} prefix={row.prefix} marked={marked} />
}

/** Reads the whole log of the scope page by page and saves it as a text file. */
function useLogDownload(run: RunDetail, scope: ConsoleScope) {
  const [state, setState] = useState<'idle' | 'busy' | 'failed'>('idle')
  const start = () => {
    setState('busy')
    // Fetching and saving both end in the same alert when they fail.
    fetchLogText(run, scope)
      .then((text) => saveText(text, logFileName(run, scope)))
      .then(
        () => setState('idle'),
        () => setState('failed'),
      )
  }
  return { busy: state === 'busy', failed: state === 'failed', start }
}

/** How long "Copied" stays on the button before it says "Copy" again. */
const COPIED_MS = 2000

/** Reads the same text Download saves and puts it on the clipboard. */
function useLogCopy(run: RunDetail, scope: ConsoleScope) {
  const [state, setState] = useState<'idle' | 'busy' | 'copied' | 'failed'>('idle')
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => () => clearTimeout(timer.current), [])
  const start = () => {
    clearTimeout(timer.current)
    setState('busy')
    fetchLogText(run, scope)
      .then((text) => navigator.clipboard.writeText(text))
      .then(
        () => setState('copied'),
        () => setState('failed'),
      )
      .then(() => {
        timer.current = setTimeout(() => setState('idle'), COPIED_MS)
      })
  }
  const label = { idle: 'Copy', busy: 'Copying', copied: 'Copied', failed: "Couldn't copy" }[state]
  return { busy: state === 'busy', label, start }
}

const lineOrder = (a: LogLine, b: LogLine) => a.at.localeCompare(b.at) || a.legId - b.legId || a.seq - b.seq

/**
 * Looks for one line of the scope that is not among the held lines by reading the log from its start, page
 * by page along `next`, until the line is found or the log ends. Returns the lines read and whether the
 * search is over (`done`); the lines are kept so the line can be drawn in its place.
 */
function useFocusedLine(run: RunDetail, scope: ConsoleScope, focusLine: FocusLine | undefined, held: LogLine[]) {
  const [fetched, setFetched] = useState<{ key: string; lines: LogLine[]; done: boolean }>({ key: '', lines: [], done: false })
  const heldRef = useRef(held)
  useEffect(() => {
    heldRef.current = held
  }, [held])
  const key = focusLine ? `${run.id}:${focusLine.legId}:${focusLine.seq}:${scopeKeyOf(scope)}` : ''

  useEffect(() => {
    if (!focusLine) return
    const isIt = (candidate: { legId: number; seq: number }) => candidate.legId === focusLine.legId && candidate.seq === focusLine.seq
    if (heldRef.current.some(isIt)) return
    let cancelled = false
    const finish = (lines: LogLine[]) => {
      if (!cancelled) setFetched({ key, lines, done: true })
    }
    void (async () => {
      const lines: LogLine[] = []
      let after = ''
      try {
        for (let page = 0; page < MAX_FOCUS_PAGES; page += 1) {
          const result = await api<LogPage>('GET', logPagePath(run.id, scope, after))
          if (cancelled) return
          const mapped = (result.lines ?? []).map((line) => ({ runId: run.id, legId: line.leg_id, seq: line.seq, at: line.at, level: line.level, text: line.text }))
          lines.push(...mapped)
          if (mapped.some(isIt)) break
          if (mapped.length < LOG_PAGE_LIMIT || !result.next || result.next === after) break
          after = result.next
        }
      } catch {
        // A log that cannot be read says the same as a line that is gone.
      }
      finish(lines)
    })()
    return () => {
      cancelled = true
    }
    // The line and the scope decide what to look for; the held lines are read once, when they change.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key])

  return fetched.key === key ? fetched : { key, lines: [] as LogLine[], done: false }
}

function scopeKeyOf(scope: ConsoleScope): string {
  return `${scope.kind}:${scope.kind === 'step' ? scope.step : scope.kind === 'service' ? scope.service : scope.kind === 'leg' ? `${scope.step}/${scope.service}` : ''}`
}

export function Console({ run, live, scope, focusLine }: { run: RunDetail; live: RunLive; scope: ConsoleScope; focusLine?: FocusLine }) {
  const [query, setQuery] = useState('')
  const [errorsOnly, setErrorsOnly] = useState(false)
  const deferredQuery = useDeferredValue(query)
  const noAccess = live.connection === 'no-access'
  const active = !isFinalRunState(run.state)

  const scopeKey = scopeKeyOf(scope)

  // Line numbers count from the first line ever held, so a line keeps its number when the oldest lines are
  // dropped at the cap and its memoised row is not redrawn. `dropped` is how many lines of this scope fell off.
  const [held, setHeld] = useState({ lines: live.lines, scopeKey, dropped: 0 })
  let dropped = held.dropped
  if (held.lines !== live.lines || held.scopeKey !== scopeKey) {
    dropped = held.scopeKey === scopeKey ? held.dropped + countDropped(held.lines, live.lines, run.legs, scope) : 0
    setHeld({ lines: live.lines, scopeKey, dropped })
  }

  // The mark belongs to one focus; clicking another line dismisses it until the focus changes.
  const focusKey = focusLine ? `${focusLine.legId}:${focusLine.seq}` : ''
  const [dismissed, setDismissed] = useState('')
  if (focusKey === '' && dismissed !== '') setDismissed('')
  const markedLine = focusLine && dismissed !== focusKey ? focusLine : undefined
  const searched = useFocusedLine(run, scope, focusLine, live.lines)

  // Lines read to find the focused line join the held ones, in the order the console keeps them.
  const lines = useMemo(() => {
    if (searched.lines.length === 0) return live.lines
    const seen = new Set(live.lines.map((line) => `${line.legId}-${line.seq}`))
    return [...searched.lines.filter((line) => !seen.has(`${line.legId}-${line.seq}`)), ...live.lines].sort(lineOrder)
  }, [live.lines, searched.lines])

  const view = useMemo(
    () => buildConsoleView(run.legs, lines, live.gaps, scope, deferredQuery, errorsOnly, dropped),
    [run.legs, lines, live.gaps, scope, deferredQuery, errorsOnly, dropped],
  )
  const focusFound = focusLine !== undefined && lines.some((line) => line.legId === focusLine.legId && line.seq === focusLine.seq)
  const lineGone = focusLine !== undefined && !focusFound && searched.done

  const download = useLogDownload(run, scope)
  const copy = useLogCopy(run, scope)

  // Follow the tail: stay at the bottom while the person is there, leave the view alone once they scrolled up.
  const bodyRef = useRef<HTMLDivElement>(null)
  const followRef = useRef(true)
  const [atBottom, setAtBottom] = useState(true)
  // A new scope starts at the tail again.
  const [seenScopeKey, setSeenScopeKey] = useState(scopeKey)
  if (seenScopeKey !== scopeKey) {
    setSeenScopeKey(scopeKey)
    setAtBottom(true)
  }

  useLayoutEffect(() => {
    followRef.current = true
  }, [scopeKey])

  useLayoutEffect(() => {
    const body = bodyRef.current
    if (body && active && followRef.current) body.scrollTop = body.scrollHeight
  }, [view, active])

  // Bring the focused line into view once it is drawn, and stop following the tail so it stays there.
  const markedKey = markedLine && focusFound ? focusKey : ''
  const shownKey = useRef('')
  useLayoutEffect(() => {
    if (markedKey === '' || shownKey.current === markedKey) return
    const element = bodyRef.current?.querySelector('.con-ln[aria-current="true"]')
    if (!element) return
    shownKey.current = markedKey
    followRef.current = false
    element.scrollIntoView?.({ block: 'center' })
  }, [markedKey, view])

  const onScroll = () => {
    const body = bodyRef.current
    if (!body) return
    const nearBottom = body.scrollHeight - body.scrollTop - body.clientHeight < BOTTOM_SLACK
    followRef.current = nearBottom
    setAtBottom(nearBottom)
  }

  const jumpToLatest = () => {
    const body = bodyRef.current
    if (body) body.scrollTop = body.scrollHeight
    followRef.current = true
    setAtBottom(true)
  }

  const onBodyClick = (event: MouseEvent<HTMLDivElement>) => {
    if (markedLine && !(event.target as HTMLElement).closest('.con-ln-focus')) setDismissed(focusKey)
  }

  const filtering = query.trim() !== '' || errorsOnly
  const errorWord = view.errors === 1 ? 'error line' : 'error lines'

  return (
    <section className="con" aria-label="Console">
      <div className="con-h">
        <div className="con-title">
          <span className="mono">{scopeTitle(scope)}</span>
          {!noAccess && <span className="con-count">{`${view.shown} of ${view.total} lines, ${view.errors} ${errorWord}`}</span>}
        </div>
        {!noAccess && (
          <div className="con-tools">
            <label className="con-search">
              <input type="search" placeholder="Filter lines" aria-label="Filter log lines" value={query} onChange={(event) => setQuery(event.target.value)} />
            </label>
            <button type="button" className={`con-tog${errorsOnly ? ' on' : ''}`} aria-pressed={errorsOnly} onClick={() => setErrorsOnly((on) => !on)}>
              Errors only
            </button>
            <button type="button" className="con-dl" disabled={download.busy} onClick={download.start}>
              {download.busy ? 'Preparing download' : 'Download'}
            </button>
            <button type="button" className="con-dl" aria-label="Copy log" disabled={copy.busy} onClick={copy.start}>
              {copy.label}
            </button>
          </div>
        )}
      </div>
      {/* For an active run "live updates stopped" is said once, by the run page, with its own Retry. */}
      {live.error && !active && (
        <div className="con-strip con-strip-error" role="alert">
          {`The log could not be read completely: ${live.error.message}. `}
          <button type="button" className="con-strip-btn" onClick={live.retry}>
            Retry
          </button>
        </div>
      )}
      {live.connection === 'reconnecting' && (
        <div className="con-strip" role="status">
          Reconnecting
        </div>
      )}
      {noAccess && (
        <div className="con-strip" role="status">
          You do not have access to logs in this environment
        </div>
      )}
      {live.truncated && !noAccess && (
        <div className="con-strip con-strip-note">
          {`Only the latest ${MAX_LINES.toLocaleString('en-US')} lines are shown. `}
          <button type="button" className="con-strip-btn" disabled={download.busy} onClick={download.start}>
            Download the full log
          </button>
        </div>
      )}
      {download.failed && (
        <div className="con-strip" role="alert">
          The log could not be downloaded. Try again.
        </div>
      )}
      {lineGone && (
        <div className="con-strip" role="status">
          {S.lineGone}
        </div>
      )}
      <div className="con-body-wrap">
        {/* A scrollable region must be reachable by keyboard so the lines can be scrolled with the arrow keys. */}
        {/* A click only dismisses the mark of a focused line; the keyboard has nothing to dismiss. */}
        {/* eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex, jsx-a11y/click-events-have-key-events, jsx-a11y/no-noninteractive-element-interactions */}
        <div ref={bodyRef} className="con-body" role="log" aria-label="Log lines" aria-live="off" tabIndex={0} onScroll={onScroll} onClick={onBodyClick}>
          {view.rows.map((row) => (
            <ConsoleRowView key={row.key} row={row} focusLine={markedLine} />
          ))}
          {!noAccess && !live.error && view.rows.length === 0 && (
            <div className="con-empty">{view.total > 0 && filtering ? 'No lines match' : 'No log lines yet'}</div>
          )}
        </div>
        {active && !atBottom && !noAccess && (
          <button type="button" className="con-jump" onClick={jumpToLatest}>
            Jump to latest
          </button>
        )}
      </div>
    </section>
  )
}
