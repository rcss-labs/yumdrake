// The run's timeline: every leg and every wait on one time axis, as a chart (keyboard and screen-reader friendly)
// or as a table with the same bars. Open or closed lives in the address (?timeline=1).
import { useId, useMemo, useRef, useState, type KeyboardEvent } from 'react'
import { useSearchParams } from 'react-router-dom'
import { isFinalRunState, type RunDetail } from '../../api/types'
import { Button, Segmented, statusTone } from '../../ui'
import { useNow } from './RunProgress'
import { barSeconds, barText, buildTimeline, percentOf, waitKindLabels, waitKinds, type Timeline, type TimelineBar, type TimelineRow } from './timelineModel'
import { clockOf, duration } from './time'
import './timeline.css'

type View = 'chart' | 'table'

const viewOptions = [
  { value: 'chart', label: 'Chart' },
  { value: 'table', label: 'Table' },
]

const legendTones = [
  { tone: 'ok', label: 'Done' },
  { tone: 'run', label: 'Running' },
  { tone: 'bad', label: 'Failed' },
  { tone: 'wait', label: 'Cancelling or unknown' },
  { tone: 'neutral', label: 'Skipped, cancelled or not started' },
] as const

function barStyle(bar: TimelineBar, timeline: Timeline) {
  const left = percentOf(bar.start, timeline)
  return { left: `${left}%`, width: `${percentOf(bar.end, timeline) - left}%` }
}

function Legend() {
  return (
    <ul className="tl-legend" aria-label="Legend">
      {legendTones.map((entry) => (
        <li key={entry.tone}>
          <span className="tl-swatch" data-tone={entry.tone} aria-hidden="true" />
          {entry.label}
        </li>
      ))}
      <li>
        <span className="tl-swatch" data-tone="run" data-kind="queued" aria-hidden="true" />
        Queued (lighter part of a bar)
      </li>
      {waitKinds.map((kind) => (
        <li key={kind}>
          <span className="tl-swatch" data-wait={kind} aria-hidden="true" />
          {waitKindLabels[kind]}
        </li>
      ))}
    </ul>
  )
}

function Chart({ timeline }: { timeline: Timeline }) {
  const { all, indexOf } = useMemo(() => {
    const bars = timeline.rows.flatMap((row) => row.bars)
    return { all: bars, indexOf: new Map(bars.map((bar, index) => [bar.id, index])) }
  }, [timeline])
  const refs = useRef(new Map<string, HTMLElement>())
  const [lastFocused, setLastFocused] = useState<string | null>(null)
  const [shown, setShown] = useState<string | null>(null)
  const tabStop = all.some((bar) => bar.id === lastFocused) ? lastFocused : (all[0]?.id ?? null)

  const move = (event: KeyboardEvent, index: number) => {
    let target: number
    switch (event.key) {
      case 'ArrowRight':
      case 'ArrowDown':
        target = Math.min(all.length - 1, index + 1)
        break
      case 'ArrowLeft':
      case 'ArrowUp':
        target = Math.max(0, index - 1)
        break
      case 'Home':
        target = 0
        break
      case 'End':
        target = all.length - 1
        break
      case 'Escape':
        setShown(null)
        return
      default:
        return
    }
    event.preventDefault()
    const next = all[target]
    if (!next) return
    refs.current.get(next.id)?.focus()
  }

  const renderRow = (row: TimelineRow) => (
    <div className="tl-row" key={row.key}>
      <div className="tl-label">
        <span>{row.label}</span>
        {row.detail && <span className="tl-detail">{row.detail}</span>}
      </div>
      <div className="tl-track">
        {row.bars.map((bar) => {
          const index = indexOf.get(bar.id) ?? 0
          const text = `${row.label}: ${barText(bar)}`
          return (
            // A focusable image: the bar is the chart's one kind of item, moved between with the arrow keys (see the group's label).
            // eslint-disable-next-line jsx-a11y/no-noninteractive-element-interactions
            <div
              key={bar.id}
              ref={(element) => {
                if (element) refs.current.set(bar.id, element)
                else refs.current.delete(bar.id)
              }}
              role="img"
              tabIndex={bar.id === tabStop ? 0 : -1}
              aria-label={text}
              className="tl-bar"
              data-kind={bar.kind}
              data-tone={bar.kind === 'wait' || bar.state === undefined ? undefined : statusTone(bar.state)}
              data-wait={bar.waitKind}
              data-open={bar.open ? '' : undefined}
              style={barStyle(bar, timeline)}
              onKeyDown={(event) => move(event, index)}
              onFocus={() => {
                setLastFocused(bar.id)
                setShown(bar.id)
              }}
              onBlur={() => setShown((current) => (current === bar.id ? null : current))}
              onMouseEnter={() => setShown(bar.id)}
              onMouseLeave={() => setShown((current) => (current === bar.id ? null : current))}
            />
          )
        })}
        {row.bars.map((bar) =>
          shown === bar.id ? (
            // The bar's label already says all this, so the tooltip is for sighted users only.
            <div key={`tip-${bar.id}`} aria-hidden="true" className="tl-tip" style={{ left: `${percentOf((bar.start + bar.end) / 2, timeline)}%` }}>
              <strong>{row.label}</strong> {barText(bar)}
            </div>
          ) : null,
        )}
      </div>
    </div>
  )

  return (
    <div className="tl-chart">
      <div className="tl-axis">
        <span>{clockOf(timeline.start)}</span>
        <span className="tl-axis-total">{duration(Math.round((timeline.end - timeline.start) / 1000))} in all</span>
        <span>{clockOf(timeline.end)}</span>
      </div>
      <div role="group" aria-label={`Run timeline chart, ${all.length} bars. Use arrow keys to move between bars.`}>
        {timeline.rows.map(renderRow)}
      </div>
    </div>
  )
}

function BarTable({ timeline }: { timeline: Timeline }) {
  return (
    <table className="tl-table">
      <caption className="tl-sr">Run timeline as a table</caption>
      <thead>
        <tr>
          <th scope="col">Row</th>
          <th scope="col">What</th>
          <th scope="col">Start</th>
          <th scope="col">End</th>
          <th scope="col">Duration</th>
          <th scope="col">Reason</th>
        </tr>
      </thead>
      <tbody>
        {timeline.rows.flatMap((row) =>
          row.bars.map((bar) => (
            <tr key={bar.id}>
              <td>{row.label}</td>
              <td>{bar.label}</td>
              <td>{clockOf(bar.start)}</td>
              <td>{bar.open ? 'now' : clockOf(bar.end)}</td>
              <td>{duration(barSeconds(bar))}</td>
              <td>{bar.reason}</td>
            </tr>
          )),
        )}
      </tbody>
    </table>
  )
}

// Only built while the panel is open: the clock ticks and the timeline is derived from the run just then.
function TimelineBody({ run }: { run: RunDetail }) {
  const [view, setView] = useState<View>('chart')
  const now = useNow(!isFinalRunState(run.state))
  const timeline = useMemo(() => buildTimeline(run, now), [run, now])
  const hasBars = timeline.rows.some((row) => row.bars.length > 0)

  return (
    <>
      <Legend />
      {hasBars ? (
        <>
          <Segmented label="Timeline view" options={viewOptions} value={view} onChange={(value) => setView(value as View)} />
          {view === 'chart' ? <Chart timeline={timeline} /> : <BarTable timeline={timeline} />}
        </>
      ) : (
        <p className="tl-empty">Nothing has started yet.</p>
      )}
    </>
  )
}

export function RunTimeline({ run }: { run: RunDetail }) {
  const panelId = useId()
  const [params, setParams] = useSearchParams()
  const open = params.get('timeline') === '1'

  const toggle = () =>
    setParams(
      (current) => {
        const next = new URLSearchParams(current)
        if (open) next.delete('timeline')
        else next.set('timeline', '1')
        return next
      },
      { replace: true },
    )

  return (
    <section aria-label="Timeline" className="tl">
      <div className="tl-head">
        <h2>Timeline</h2>
        <Button type="button" aria-expanded={open} aria-controls={panelId} onClick={toggle}>
          {open ? 'Hide timeline' : 'Show timeline'}
        </Button>
      </div>
      <div id={panelId} className="tl-panel" hidden={!open}>
        {open && <TimelineBody run={run} />}
      </div>
    </section>
  )
}
