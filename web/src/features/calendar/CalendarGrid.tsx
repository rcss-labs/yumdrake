import { Fragment } from 'react'
import { Link } from 'react-router-dom'
import type { WeekStart } from '../../api/types'
import { Icon, runStatusLabels, statusTone, type RunStatus, type StatusTone } from '../../ui'
import { cx } from '../../ui/classnames'
import {
  dayLabel,
  type CalendarBand,
  type CalendarDay,
  type CalendarEntry,
  type CalendarView,
  type CalendarWeek,
  type WindowBand,
} from './calendarModel'
import './calendar.css'

export interface CalendarGridProps {
  view: CalendarView
  weeks: CalendarWeek[]
  /** Where a month cell's "+N more" link goes: the week view of that day. */
  weekHref: (dayKey: string) => string
  /** Whether the viewer may open the change windows page; other viewers get the bands without a link. */
  canOpenWindows: boolean
  /** The first column's weekday; it must match how `weeks` were built. */
  weekStart: WeekStart
}

const WEEKDAYS_FROM_SUNDAY = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat']
const WEEKDAYS_FROM_MONDAY = [...WEEKDAYS_FROM_SUNDAY.slice(1), 'Sun']
/** A month cell shows this many entries before its "+N more" link. */
const MONTH_ENTRY_LIMIT = 3

/** The month or week table: the freeze and change window band rows above each week's day row. */
export function CalendarGrid({ view, weeks, weekHref, canOpenWindows, weekStart }: CalendarGridProps) {
  const weekdays = weekStart === 'monday' ? WEEKDAYS_FROM_MONDAY : WEEKDAYS_FROM_SUNDAY
  return (
    <div className="cal-scroll">
      <table aria-label="Calendar" className={cx('cal-grid', 'cal-' + view)}>
        <thead>
          <tr>
            {weekdays.map((name) => (
              <th key={name} scope="col">
                {name}
              </th>
            ))}
          </tr>
        </thead>
        {weeks.map((week) => (
          <tbody key={week.key}>
            {week.bands.map((band) => (
              <BandRow key={band.key} band={band} />
            ))}
            {week.windowRows.map((row) => (
              <WindowRow key={row[0]?.key} bands={row} canOpenWindows={canOpenWindows} />
            ))}
            <tr className="cal-days">
              {week.days.map((day) => (
                <DayCell key={day.key} day={day} view={view} weekHref={weekHref} />
              ))}
            </tr>
          </tbody>
        ))}
      </table>
    </div>
  )
}

function BandRow({ band }: { band: CalendarBand }) {
  const afterSpan = 7 - band.startCol - band.span
  return (
    <tr className="cal-band-row">
      {band.startCol > 0 && <td colSpan={band.startCol} />}
      <td colSpan={band.span}>
        <Link
          className={cx(
            'cal-band',
            !band.active && 'cal-band-ended',
            band.continuesBefore && 'cal-band-before',
            band.continuesAfter && 'cal-band-after',
          )}
          to={band.href}
          aria-label={band.label}
        >
          <Icon name="freeze" /> {band.title} · {band.detail}
        </Link>
      </td>
      {afterSpan > 0 && <td colSpan={afterSpan} />}
    </tr>
  )
}

/** One row of change window spans: the spans do not overlap, so they share the row's columns. */
function WindowRow({ bands, canOpenWindows }: { bands: WindowBand[]; canOpenWindows: boolean }) {
  // Bands come in start order and do not overlap: each gap is the columns between the previous end and this start.
  const ends = bands.map((band) => band.startCol + band.span)
  const lastEnd = ends.at(-1) ?? 0
  return (
    <tr className="cal-band-row">
      {bands.map((band, index) => {
        const previousEnd = index === 0 ? 0 : (ends[index - 1] ?? 0)
        const gap = band.startCol - previousEnd
        return (
          <Fragment key={band.key}>
            {gap > 0 && <td colSpan={gap} />}
            <td colSpan={band.span}>
              <WindowBandLink band={band} canOpen={canOpenWindows} />
            </td>
          </Fragment>
        )
      })}
      {lastEnd < 7 && <td colSpan={7 - lastEnd} />}
    </tr>
  )
}

function WindowBandLink({ band, canOpen }: { band: WindowBand; canOpen: boolean }) {
  const className = cx(
    'cal-band',
    'cal-band-window',
    band.continuesBefore && 'cal-band-before',
    band.continuesAfter && 'cal-band-after',
  )
  const content = (
    <>
      <Icon name="calendar" /> {band.title} · {band.detail}
    </>
  )
  const title = `${band.description}, ${band.time}`
  if (!canOpen) {
    return (
      <span className={className} role="note" aria-label={band.label} title={title}>
        {content}
      </span>
    )
  }
  return (
    <Link className={className} to={band.href} aria-label={band.label} title={title}>
      {content}
    </Link>
  )
}

function DayCell({
  day,
  view,
  weekHref,
}: {
  day: CalendarDay
  view: CalendarView
  weekHref: (dayKey: string) => string
}) {
  const monthView = view === 'month'
  const shown = monthView ? day.entries.slice(0, MONTH_ENTRY_LIMIT) : day.entries
  const hidden = day.entries.length - shown.length
  const label = dayLabel(day.date)
  return (
    <td className={cx('cal-day', !day.inMonth && 'cal-out', day.isToday && 'cal-today')} aria-label={label}>
      <div className="cal-daynum">{day.date.getDate()}</div>
      <ul className="cal-entries">
        {shown.map((entry) => (
          <li key={entry.key}>
            <EntryLink entry={entry} showDetail={!monthView} />
          </li>
        ))}
      </ul>
      {hidden > 0 && (
        <Link className="cal-more" to={weekHref(day.key)} aria-label={`${hidden} more on ${label}`}>
          +{hidden} more
        </Link>
      )}
    </td>
  )
}

function EntryLink({ entry, showDetail }: { entry: CalendarEntry; showDetail: boolean }) {
  return (
    <Link className={cx('cal-entry', 'cal-entry-' + entry.kind)} to={entry.href} aria-label={entry.label}>
      <span className="cal-dot" data-tone={dotTone(entry)} aria-hidden="true" />
      <span className="cal-entry-text">
        <time dateTime={entry.at}>{entry.time}</time> {entry.title}
        {showDetail && <span className="cal-entry-detail">{entry.detail}</span>}
      </span>
    </Link>
  )
}

/** A run's dot takes its status tone; an occurrence (or a state the UI does not know) is neutral. */
function dotTone(entry: CalendarEntry): StatusTone {
  return entry.kind === 'run' && entry.state in runStatusLabels ? statusTone(entry.state as RunStatus) : 'neutral'
}
