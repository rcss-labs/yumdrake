import { Link } from 'react-router-dom'
import { Icon, runStatusLabels, statusTone, type RunStatus, type StatusTone } from '../../ui'
import { cx } from '../../ui/classnames'
import type { CalendarBand, CalendarDay, CalendarEntry, CalendarView, CalendarWeek, WindowBand } from './calendarModel'
import './calendar.css'

export interface CalendarGridProps {
  view: CalendarView
  weeks: CalendarWeek[]
  /** Where a month cell's "+N more" link goes: the week view of that day. */
  weekHref: (dayKey: string) => string
}

const WEEKDAYS = ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun']
/** A month cell shows this many entries before its "+N more" link. */
const MONTH_ENTRY_LIMIT = 3

/** The month or week table: the freeze and change window band rows above each week's day row. */
export function CalendarGrid({ view, weeks, weekHref }: CalendarGridProps) {
  return (
    <div className="cal-scroll">
      <table aria-label="Calendar" className={cx('cal-grid', 'cal-' + view)}>
        <thead>
          <tr>
            {WEEKDAYS.map((name) => (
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
            {week.windowBands.map((band) => (
              <BandRow key={band.key} band={band} />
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

function BandRow({ band }: { band: CalendarBand | WindowBand }) {
  const afterSpan = 7 - band.startCol - band.span
  const isWindow = 'windowId' in band
  return (
    <tr className="cal-band-row">
      {band.startCol > 0 && <td colSpan={band.startCol} />}
      <td colSpan={band.span}>
        <Link
          className={cx(
            'cal-band',
            isWindow ? 'cal-band-window' : !band.active && 'cal-band-ended',
            band.continuesBefore && 'cal-band-before',
            band.continuesAfter && 'cal-band-after',
          )}
          to={band.href}
          aria-label={band.label}
          title={isWindow ? `${band.description}, ${band.time}` : undefined}
        >
          <Icon name={isWindow ? 'calendar' : 'freeze'} /> {band.title} · {band.detail}
        </Link>
      </td>
      {afterSpan > 0 && <td colSpan={afterSpan} />}
    </tr>
  )
}

function DayCell({ day, view, weekHref }: { day: CalendarDay; view: CalendarView; weekHref: (dayKey: string) => string }) {
  const monthView = view === 'month'
  const shown = monthView ? day.entries.slice(0, MONTH_ENTRY_LIMIT) : day.entries
  const hidden = day.entries.length - shown.length
  const dayLabel = day.date.toLocaleDateString('en-GB', { weekday: 'short', day: 'numeric', month: 'short' })
  return (
    <td className={cx('cal-day', !day.inMonth && 'cal-out', day.isToday && 'cal-today')} aria-label={dayLabel}>
      <div className="cal-daynum">{day.date.getDate()}</div>
      <ul className="cal-entries">
        {shown.map((entry) => (
          <li key={entry.key}>
            <EntryLink entry={entry} showDetail={!monthView} />
          </li>
        ))}
      </ul>
      {hidden > 0 && (
        <Link className="cal-more" to={weekHref(day.key)} aria-label={`${hidden} more on ${dayLabel}`}>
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
