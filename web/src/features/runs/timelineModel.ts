// The run timeline: every leg of a run, and what the run waited for, on one time axis. Pure; RunTimeline renders it.
import type { LegState, RunDetail, WaitKind } from '../../api/types'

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

/** The timeline of a run at `now` (epoch milliseconds). */
export function buildTimeline(run: RunDetail, now: number): Timeline {
  void run
  return { start: now, end: now + 1000, rows: [] }
}

/** Where `at` sits on the axis, in percent (0 to 100, clamped). */
export function percentOf(at: number, timeline: Timeline): number {
  void at
  void timeline
  return 0
}

/** One sentence for a bar's tooltip, aria-label and table: "<label>, <start> to <end or 'now'> (<duration>). <reason>." */
export function barText(bar: TimelineBar): string {
  void bar
  return ''
}
