// Pure date arithmetic and layout for the Calendar page. Every day boundary is in the browser's own time
// zone (local Date methods), and weeks start on Monday. Task W1 implements the functions; the types are fixed.
import type { CalendarResponse } from '../../api/types'

export type CalendarView = 'month' | 'week'

/** A run or a schedule occurrence, placed on the day of its `at` time. */
export interface CalendarEntry {
  /** `run-<id>` or `occurrence-<schedule_id>-<at>`. */
  key: string
  kind: 'run' | 'occurrence'
  /** ISO time: a run's created_at, an occurrence's at. */
  at: string
  /** "HH:MM", local, 24-hour. */
  time: string
  /** A run's job_title (job_id when empty); an occurrence's schedule name. */
  title: string
  /** The environment. */
  detail: string
  /** `/runs/<id>` or `/schedules/<schedule_id>`. */
  href: string
  /** A run's state; "scheduled" for an occurrence. */
  state: string
  /**
   * The link's accessible name. Run: `Run #<id> <title> in <detail>, <runStatusLabels[state]> at <time>`.
   * Occurrence: `<title> scheduled in <detail> at <time>`.
   */
  label: string
}

/** One freeze's part inside one week row. */
export interface CalendarBand {
  /** `freeze-<id>-<week key>`. */
  key: string
  freezeId: number
  /** The freeze's reason. */
  title: string
  /** The environment. */
  detail: string
  /** 0 (Monday) .. 6 (Sunday): the column of the first day the freeze touches in this week. */
  startCol: number
  /** Days covered in this week, 1..7. */
  span: number
  active: boolean
  /** Always `/freezes`: a freeze has no page of its own. */
  href: string
  /** The freeze started before this week / goes on after it. */
  continuesBefore: boolean
  continuesAfter: boolean
  /** The link's accessible name: `Freeze: <title>, <detail>` plus `, ended` when not active. */
  label: string
}

export interface CalendarDay {
  date: Date
  /** "YYYY-MM-DD", local. */
  key: string
  /** Month view: the day is in the anchor's month. Week view: always true. */
  inMonth: boolean
  isToday: boolean
  /** Sorted by `at`, then `key`. */
  entries: CalendarEntry[]
}

export interface CalendarWeek {
  /** The key of its Monday. */
  key: string
  /** Seven days, Monday first. */
  days: CalendarDay[]
  /** Sorted by the freeze's starts_at, then freeze id. */
  bands: CalendarBand[]
}

/** "YYYY-MM-DD" of the local date. */
export function dayKey(date: Date): string {
  throw new Error(`not implemented: ${date.toISOString()}`)
}

/** Local midnight of the Monday on or before `date`. */
export function startOfWeek(date: Date): Date {
  throw new Error(`not implemented: ${date.toISOString()}`)
}

/** A "YYYY-MM-DD" value as local midnight; local midnight of `now` when the value is missing or not a real date. */
export function parseAnchor(value: string | null, now: Date): Date {
  throw new Error(`not implemented: ${value} ${now.toISOString()}`)
}

/**
 * The range the view shows, [from, to). Month: from the Monday on or before the 1st of the anchor's month,
 * 42 days (six weeks). Week: from the Monday on or before the anchor, 7 days.
 */
export function visibleRange(view: CalendarView, anchor: Date): { from: Date; to: Date } {
  throw new Error(`not implemented: ${view} ${anchor.toISOString()}`)
}

/** The anchor one step back (-1) or forward (1): month → the 1st of the previous/next month; week → 7 days. */
export function shiftAnchor(view: CalendarView, anchor: Date, step: -1 | 1): Date {
  throw new Error(`not implemented: ${view} ${anchor.toISOString()} ${step}`)
}

/** Month: "December 2026". Week: "7 Dec – 13 Dec 2026" (the year of the Sunday; en-GB short months, en dash). */
export function rangeTitle(view: CalendarView, anchor: Date): string {
  throw new Error(`not implemented: ${view} ${anchor.toISOString()}`)
}

/** The weeks of the visible range with their days, entries and freeze bands. */
export function buildWeeks(view: CalendarView, anchor: Date, data: CalendarResponse, now: Date): CalendarWeek[] {
  throw new Error(`not implemented: ${view} ${anchor.toISOString()} ${data.from} ${now.toISOString()}`)
}
