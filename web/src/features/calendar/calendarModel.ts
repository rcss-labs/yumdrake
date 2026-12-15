// Pure date arithmetic and layout for the Calendar page. Every day boundary is in the browser's own time
// zone (local Date methods), and weeks start on the instance's configured first day of the week (Sunday or Monday).
import type { CalendarResponse, WeekStart } from '../../api/types'
import { runStatusLabels, type RunStatus } from '../../ui'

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
  /** 0 (the first day of the week) .. 6: the column of the first day the freeze touches in this week. */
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

/** One change window span's part inside one week row. Like a freeze band, but with no active flag and its own page. */
export interface WindowBand {
  /** `window-<window_id>-<starts_at>-<week key>`. */
  key: string
  windowId: number
  /** The window's name. */
  title: string
  /** The environment, or `label <label>` when the window names a label. */
  detail: string
  /** 0 (the first day of the week) .. 6: the column of the first day the span touches in this week. */
  startCol: number
  /** Days covered in this week, 1..7. */
  span: number
  /** Always `/admin/change-windows`: the page that lists the windows. */
  href: string
  /** The span started before this week / goes on after it. */
  continuesBefore: boolean
  continuesAfter: boolean
  /** The window's timing in words, such as "Tue-Thu 09:00-16:00 Europe/Berlin". */
  description: string
  /** The span's local start and end, "HH:MM-HH:MM". */
  time: string
  /** The link's accessible name: `Change window: <title>, <detail>, <description>`. */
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
  /** The key of its first day. */
  key: string
  /** Seven days, the configured first day of the week first. */
  days: CalendarDay[]
  /** Sorted by the freeze's starts_at, then freeze id. */
  bands: CalendarBand[]
  /**
   * Change window spans laid out in rows, first-fit: each span takes the first row where none of its columns is
   * taken. Rows are filled in the order of the spans' starts_at, then window id.
   */
  windowRows: WindowBand[][]
}

/** The local day as the calendar shows it, such as "Tue 15 Dec". */
export function dayLabel(date: Date): string {
  return date.toLocaleDateString('en-GB', { weekday: 'short', day: 'numeric', month: 'short' })
}

/** "YYYY-MM-DD" of the local date. */
export function dayKey(date: Date): string {
  return `${String(date.getFullYear()).padStart(4, '0')}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}`
}

/** Local midnight of the first day of the week (Sunday or Monday) on or before `date`. */
export function startOfWeek(date: Date, weekStart: WeekStart): Date {
  const daysSinceStart = (date.getDay() - (weekStart === 'monday' ? 1 : 0) + 7) % 7
  return addDays(localMidnight(date), -daysSinceStart)
}

/** A "YYYY-MM-DD" value as local midnight; local midnight of `now` when the value is missing or not a real date. */
export function parseAnchor(value: string | null, now: Date): Date {
  const today = localMidnight(now)
  const match = value ? /^(\d{4})-(\d{2})-(\d{2})$/.exec(value) : null
  if (!match) return today
  const year = Number(match[1])
  const month = Number(match[2])
  const day = Number(match[3])
  const date = new Date(year, month - 1, day)
  const isRealDate = date.getFullYear() === year && date.getMonth() === month - 1 && date.getDate() === day
  return isRealDate ? date : today
}

/**
 * The range the view shows, [from, to). Month: from the first day of the week on or before the 1st of the
 * anchor's month, 42 days (six weeks). Week: from the first day of the week on or before the anchor, 7 days.
 */
export function visibleRange(view: CalendarView, anchor: Date, weekStart: WeekStart): { from: Date; to: Date } {
  if (view === 'month') {
    const from = startOfWeek(new Date(anchor.getFullYear(), anchor.getMonth(), 1), weekStart)
    return { from, to: addDays(from, 42) }
  }
  const from = startOfWeek(anchor, weekStart)
  return { from, to: addDays(from, 7) }
}

/** The anchor one step back (-1) or forward (1): month → the 1st of the previous/next month; week → 7 days. */
export function shiftAnchor(view: CalendarView, anchor: Date, step: -1 | 1): Date {
  if (view === 'month') return new Date(anchor.getFullYear(), anchor.getMonth() + step, 1)
  return addDays(localMidnight(anchor), 7 * step)
}

/** Month: "December 2026". Week: "7 Dec – 13 Dec 2026" (the year of the last day; en-GB short months, en dash). */
export function rangeTitle(view: CalendarView, anchor: Date, weekStart: WeekStart): string {
  if (view === 'month') {
    return new Intl.DateTimeFormat('en-GB', { month: 'long', year: 'numeric' }).format(anchor)
  }
  const first = startOfWeek(anchor, weekStart)
  const last = addDays(first, 6)
  const short = new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'short' })
  return `${short.format(first)} – ${short.format(last)} ${last.getFullYear()}`
}

/** The weeks of the visible range with their days, entries and freeze bands. */
export function buildWeeks(
  view: CalendarView,
  anchor: Date, data: CalendarResponse,
  now: Date,
  weekStart: WeekStart,
): CalendarWeek[] {
  const { from } = visibleRange(view, anchor, weekStart)
  const todayKey = dayKey(now)
  const rows: { week: CalendarWeek; start: Date }[] = []
  const dayByKey = new Map<string, CalendarDay>()
  const weekCount = view === 'month' ? 6 : 1

  for (let w = 0; w < weekCount; w++) {
    const weekStart = addDays(from, 7 * w)
    const days: CalendarDay[] = []
    for (let i = 0; i < 7; i++) {
      const date = addDays(weekStart, i)
      const day: CalendarDay = {
        date,
        key: dayKey(date),
        inMonth: view === 'week' || (date.getFullYear() === anchor.getFullYear() && date.getMonth() === anchor.getMonth()),
        isToday: dayKey(date) === todayKey,
        entries: [],
      }
      days.push(day)
      dayByKey.set(day.key, day)
    }
    rows.push({ week: { key: dayKey(weekStart), days, bands: [], windowRows: [] }, start: weekStart })
  }

  for (const entry of [...data.runs.map(runEntry), ...data.occurrences.map(occurrenceEntry)]) {
    dayByKey.get(dayKey(new Date(entry.at)))?.entries.push(entry)
  }
  for (const day of dayByKey.values()) {
    day.entries.sort((a, b) => Date.parse(a.at) - Date.parse(b.at) || compareText(a.key, b.key))
  }

  const freezes = [...data.freezes].sort(
    (a, b) => Date.parse(a.starts_at) - Date.parse(b.starts_at) || a.id - b.id,
  )
  for (const freeze of freezes) {
    const starts = Date.parse(freeze.starts_at)
    const ends = Date.parse(freeze.ends_at)
    for (const { week, start } of rows) {
      const cells = cellsInWeek(week, start, starts, ends)
      if (!cells) continue
      week.bands.push({
        key: `freeze-${freeze.id}-${week.key}`,
        freezeId: freeze.id,
        title: freeze.reason,
        detail: freeze.environment,
        ...cells,
        active: freeze.active,
        href: '/freezes',
        label: `Freeze: ${freeze.reason}, ${freeze.environment}${freeze.active ? '' : ', ended'}`,
      })
    }
  }

  const windows = [...(data.change_windows ?? [])].sort(
    (a, b) => Date.parse(a.starts_at) - Date.parse(b.starts_at) || a.window_id - b.window_id,
  )
  for (const window of windows) {
    const starts = Date.parse(window.starts_at)
    const ends = Date.parse(window.ends_at)
    const detail = window.environment || `label ${window.label}`
    const startDate = new Date(starts)
    const time = `${clock(startDate)}-${windowEndClock(startDate, new Date(ends))}`
    for (const { week, start } of rows) {
      const cells = cellsInWeek(week, start, starts, ends)
      if (!cells) continue
      placeInFirstRow(week.windowRows, {
        key: `window-${window.window_id}-${window.starts_at}-${week.key}`,
        windowId: window.window_id,
        title: window.name,
        detail,
        ...cells,
        href: '/admin/change-windows',
        description: window.description,
        time,
        label: `Change window: ${window.name}, ${detail}, ${dayLabel(startDate)} ${time}`,
      })
    }
  }

  return rows.map((row) => row.week)
}

/** Puts the band in the first row whose bands leave its columns free, or in a new row after the last one. */
function placeInFirstRow(rows: WindowBand[][], band: WindowBand): void {
  const bandEnd = band.startCol + band.span
  const row = rows.find((bands) =>
    bands.every((other) => other.startCol + other.span <= band.startCol || other.startCol >= bandEnd),
  )
  if (row) row.push(band)
  else rows.push([band])
}

/** A span's end as "HH:MM"; "24:00" when it ends at local midnight of the day after its start's day. */
function windowEndClock(start: Date, end: Date): string {
  const nextMidnight = addDays(localMidnight(start), 1).getTime()
  return end.getTime() === nextMidnight ? '24:00' : clock(end)
}

/**
 * The part of a span [starts, ends) inside one week row, or null when the span misses the week. The span's last
 * millisecond decides the last column, so a span ending at local midnight does not spill into the next day.
 */
function cellsInWeek(
  week: CalendarWeek,
  weekStart: Date,
  starts: number,
  ends: number,
): { startCol: number; span: number; continuesBefore: boolean; continuesAfter: boolean } | null {
  const weekBegin = weekStart.getTime()
  const weekEnd = addDays(weekStart, 7).getTime()
  if (!(starts < weekEnd && ends > weekBegin)) return null
  const startCol = week.days.findIndex((d) => d.key === dayKey(new Date(Math.max(starts, weekBegin))))
  const endCol = week.days.findIndex((d) => d.key === dayKey(new Date(Math.min(ends - 1, weekEnd - 1))))
  return {
    startCol,
    span: Math.max(endCol - startCol + 1, 1),
    continuesBefore: starts < weekBegin,
    continuesAfter: ends > weekEnd,
  }
}

function pad2(n: number): string {
  return String(n).padStart(2, '0')
}

/** The same calendar day at local midnight. */
function localMidnight(date: Date): Date {
  return new Date(date.getFullYear(), date.getMonth(), date.getDate())
}

/** `days` calendar days after `date`, at local midnight; never adds milliseconds, so DST keeps the day. */
function addDays(date: Date, days: number): Date {
  return new Date(date.getFullYear(), date.getMonth(), date.getDate() + days)
}

function clock(date: Date): string {
  return `${pad2(date.getHours())}:${pad2(date.getMinutes())}`
}

function compareText(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0
}

function runEntry(run: CalendarResponse['runs'][number]): CalendarEntry {
  const time = clock(new Date(run.created_at))
  const title = run.job_title || run.job_id
  const status = runStatusLabels[run.state as RunStatus] ?? run.state
  return {
    key: `run-${run.id}`,
    kind: 'run',
    at: run.created_at,
    time,
    title,
    detail: run.environment,
    href: `/runs/${run.id}`,
    state: run.state,
    label: `Run #${run.id} ${title} in ${run.environment}, ${status} at ${time}`,
  }
}

function occurrenceEntry(occurrence: CalendarResponse['occurrences'][number]): CalendarEntry {
  const time = clock(new Date(occurrence.at))
  return {
    key: `occurrence-${occurrence.schedule_id}-${occurrence.at}`,
    kind: 'occurrence',
    at: occurrence.at,
    time,
    title: occurrence.name,
    detail: occurrence.environment,
    href: `/schedules/${occurrence.schedule_id}`,
    state: 'scheduled',
    label: `${occurrence.name} scheduled in ${occurrence.environment} at ${time}`,
  }
}
