// The run timeline: every leg of a run, and what the run waited for, on one time axis. Pure; RunTimeline renders it.
import { isFinalRunState, type LegKind, type LegState, type RunDetail, type RunLeg, type RunWait, type WaitKind } from '../../api/types'
import { statusLabel } from '../../ui/status'
import { clockOf, duration } from './time'

/** The names the timeline gives each kind of wait (legend, tooltips, table). */
export const waitKindLabels: Record<WaitKind, string> = {
  approval: 'Approval',
  lock: 'Lock',
  freeze: 'Freeze',
  capacity: 'Capacity',
  wave: 'Batch wave',
}

/** The order of the legend. */
export const waitKinds: readonly WaitKind[] = ['approval', 'lock', 'freeze', 'capacity', 'wave']

export interface TimelineBar {
  /** Unique within the timeline: `leg-<id>`, `queued-<id>`, `wait-<index in run.waits>-<leg id or run>`. */
  id: string
  /** leg: the leg running (started to finished); queued: queued until started; wait: one of run.waits. */
  kind: 'leg' | 'queued' | 'wait'
  /** The leg's state, for kind leg and queued. */
  state?: LegState
  /** For kind wait. */
  waitKind?: WaitKind
  /** Epoch milliseconds. */
  start: number
  /** Epoch milliseconds; now for an open bar. */
  end: number
  /** True while the bar has no end yet (the leg still runs or is queued, the run still waits). */
  open: boolean
  /** What the bar is, in words: the leg state's label, "Queued", or "Waiting: <wait kind label>". */
  label: string
  /** The wait's reason; "" for leg and queued bars (a failed leg's failure_short goes here). */
  reason: string
}

export interface TimelineRow {
  /** `run` for the run-level wait row, else `leg-<id>`. */
  key: string
  /** "Run", or "<step> · <service>" for a step leg, or "Resolve" / "Revalidate" for those legs (as By step names them). */
  label: string
  /** The leg's state label; "" for the run row. */
  detail: string
  legId: number | null
  bars: TimelineBar[]
}

export interface Timeline {
  /** Epoch milliseconds of the axis' left and right ends; end > start. */
  start: number
  end: number
  rows: TimelineRow[]
}

const LEG_KIND_ORDER: Record<LegKind, number> = { resolve: 0, revalidate: 1, step: 2 }
const UNKNOWN_RANK = Number.MAX_SAFE_INTEGER

/** Epoch milliseconds of an ISO time, NaN when it is null or not a time. */
const time = (iso: string | null | undefined): number => (iso ? Date.parse(iso) : NaN)

/** Where open bars end: `at` is now for a live run, or finished_at when the run is over (`settled`, nothing is still going). */
interface Edge {
  at: number
  settled: boolean
}

function waitBar(wait: RunWait, index: number, owner: string, edge: Edge): TimelineBar {
  const open = wait.ended_at === null && !edge.settled
  return {
    id: `wait-${index}-${owner}`,
    kind: 'wait',
    waitKind: wait.kind,
    start: time(wait.started_at),
    end: wait.ended_at === null ? edge.at : time(wait.ended_at),
    open,
    label: `Waiting: ${waitKindLabels[wait.kind]}`,
    reason: wait.reason,
  }
}

function legLabel(leg: RunLeg): string {
  if (leg.kind === 'resolve') return 'Resolve'
  if (leg.kind === 'revalidate') return 'Revalidate'
  return `${leg.step} · ${leg.service}`
}

function legBars(leg: RunLeg, waits: RunWait[], edge: Edge): TimelineBar[] {
  const bars: TimelineBar[] = []
  waits.forEach((wait, index) => {
    if (leg.step_id !== null && wait.step_id === leg.step_id && wait.batch === leg.batch) {
      bars.push(waitBar(wait, index, String(leg.id), edge))
    }
  })

  const queuedAt = time(leg.queued_at)
  if (!Number.isNaN(queuedAt)) {
    const startedAt = time(leg.started_at)
    const finishedAt = time(leg.finished_at)
    const queuedEnd = !Number.isNaN(startedAt) ? startedAt : !Number.isNaN(finishedAt) ? finishedAt : edge.at
    bars.push({
      id: `queued-${leg.id}`,
      kind: 'queued',
      state: leg.state,
      start: queuedAt,
      end: queuedEnd,
      open: leg.started_at === null && leg.finished_at === null && !edge.settled,
      label: 'Queued',
      reason: '',
    })
  }

  const startedAt = time(leg.started_at)
  if (!Number.isNaN(startedAt)) {
    const finishedAt = time(leg.finished_at)
    bars.push({
      id: `leg-${leg.id}`,
      kind: 'leg',
      state: leg.state,
      start: startedAt,
      end: Number.isNaN(finishedAt) ? edge.at : finishedAt,
      open: Number.isNaN(finishedAt) && !edge.settled,
      label: statusLabel(leg.state),
      reason: leg.failure_short,
    })
  }
  return bars
}

/** The timeline of a run at `now` (epoch milliseconds). */
export function buildTimeline(run: RunDetail, now: number): Timeline {
  const waits = run.waits ?? []
  const runFinishedAt = time(run.finished_at)
  const settled = isFinalRunState(run.state) && !Number.isNaN(runFinishedAt)
  const edge: Edge = { at: settled ? runFinishedAt : now, settled }
  const rows: TimelineRow[] = []

  const runWaits = waits.flatMap((wait, index) => (wait.step_id === null ? [waitBar(wait, index, 'run', edge)] : []))
  if (runWaits.length > 0) {
    rows.push({ key: 'run', label: 'Run', detail: '', legId: null, bars: runWaits })
  }

  const stepPosition = new Map(run.steps.map((step) => [step.id, step.position]))
  const serviceOrder = new Map<string, number>()
  for (const leg of run.legs) {
    if (!serviceOrder.has(leg.service)) serviceOrder.set(leg.service, serviceOrder.size)
  }
  const rank = (value: number | undefined) => value ?? UNKNOWN_RANK
  const positionOf = (leg: RunLeg) => rank(leg.step_id === null ? undefined : stepPosition.get(leg.step_id))
  const legs = [...run.legs].sort(
    (a, b) =>
      LEG_KIND_ORDER[a.kind] - LEG_KIND_ORDER[b.kind] ||
      positionOf(a) - positionOf(b) ||
      rank(serviceOrder.get(a.service)) - rank(serviceOrder.get(b.service)) ||
      a.id - b.id,
  )
  for (const leg of legs) {
    rows.push({
      key: `leg-${leg.id}`,
      label: legLabel(leg),
      detail: statusLabel(leg.state),
      legId: leg.id,
      bars: legBars(leg, waits, edge),
    })
  }

  const bars = rows.flatMap((row) => row.bars)
  const starts = [time(run.created_at), ...bars.map((bar) => bar.start)].filter((value) => !Number.isNaN(value))
  const ends = bars.map((bar) => bar.end)
  const finishedAt = time(run.finished_at)
  if (!Number.isNaN(finishedAt)) ends.push(finishedAt)
  if (!isFinalRunState(run.state)) ends.push(now)

  const start = starts.length > 0 ? Math.min(...starts) : now
  const latest = ends.length > 0 ? Math.max(...ends) : now
  return { start, end: latest <= start ? start + 1000 : latest, rows }
}

/** Where `at` sits on the axis, in percent (0 to 100, clamped). */
export function percentOf(at: number, timeline: Timeline): number {
  const percent = ((at - timeline.start) / (timeline.end - timeline.start)) * 100
  return Math.min(100, Math.max(0, percent))
}

/** Seconds a bar spans, rounded. */
export const barSeconds = (bar: TimelineBar): number => Math.round((bar.end - bar.start) / 1000)

/** One sentence for a bar's tooltip, aria-label and table: "<label>, <start> to <end or 'now'> (<duration>). <reason>." */
export function barText(bar: TimelineBar): string {
  const span = `${bar.label}, ${clockOf(bar.start)} to ${bar.open ? 'now' : clockOf(bar.end)} (${duration(barSeconds(bar))}).`
  if (bar.reason === '') return span
  const reason = bar.reason.charAt(0).toUpperCase() + bar.reason.slice(1)
  return `${span} ${reason}${reason.endsWith('.') ? '' : '.'}`
}
