import { useSearchParams } from 'react-router-dom'
import { useMe } from '../../auth/session'
import { useInventory } from '../admin/connectionsQueries'
import { Button, ErrorState, Field, Loading, Note, PageHeader, Segmented, Select } from '../../ui'
import { CalendarGrid } from './CalendarGrid'
import { buildWeeks, dayKey, parseAnchor, rangeTitle, shiftAnchor, visibleRange, type CalendarView } from './calendarModel'
import { SubscribePanel } from './SubscribePanel'
import { useWeekStart } from '../settings/queries'
import { useCalendar } from './queries'
import './calendar.css'

const viewOptions = [
  { value: 'month', label: 'Month' },
  { value: 'week', label: 'Week' },
]

/** The Calendar page: freezes as bands, schedule occurrences and runs as entries, filtered by environment and label. */
export function CalendarPage() {
  const [params, setParams] = useSearchParams()
  const me = useMe()
  const weekStart = useWeekStart()
  const view: CalendarView = params.get('view') === 'week' ? 'week' : 'month'
  const environment = params.get('environment') ?? ''
  const label = params.get('label') ?? ''
  const now = new Date()
  const anchor = parseAnchor(params.get('date'), now)
  const { from, to } = visibleRange(view, anchor, weekStart)
  const calendar = useCalendar({ from: from.toISOString(), to: to.toISOString(), environment, label })
  const inventory = useInventory()
  const environments = inventory.data?.environments ?? []
  const labels = [...new Set(environments.map((item) => item.label))].sort()

  // Writes the given URL parameters; an empty value drops the parameter.
  const update = (changes: Record<string, string>) => {
    const next = new URLSearchParams(params)
    for (const [name, value] of Object.entries(changes)) {
      if (value === '') next.delete(name)
      else next.set(name, value)
    }
    setParams(next)
  }

  const weekHref = (key: string) => {
    const next = new URLSearchParams(params)
    next.set('view', 'week')
    next.set('date', key)
    return `/calendar?${next.toString()}`
  }

  const truncated = calendar.data?.runs_truncated || calendar.data?.occurrences_truncated
  const windowsTruncated = calendar.data?.change_windows_truncated === true

  return (
    <>
      <PageHeader
        title="Calendar"
        lead="Freezes, change windows, schedules and runs in one place: check before you plan a release."
      />
      <div className="cal-toolbar">
        <div className="cal-nav">
          <Button aria-label={`Previous ${view}`} onClick={() => update({ date: dayKey(shiftAnchor(view, anchor, -1)) })}>
            Previous
          </Button>
          <Button onClick={() => update({ date: '' })}>Today</Button>
          <Button aria-label={`Next ${view}`} onClick={() => update({ date: dayKey(shiftAnchor(view, anchor, 1)) })}>
            Next
          </Button>
        </div>
        <h2 className="cal-title">{rangeTitle(view, anchor, weekStart)}</h2>
        <Segmented label="View" value={view} onChange={(value) => update({ view: value })} options={viewOptions} />
        <Field label="Environment" className="cal-field">
          <Select size="sm" value={environment} onChange={(event) => update({ environment: event.target.value })}>
            <option value="">All environments</option>
            {environments.map((item) => (
              <option key={item.name} value={item.name}>
                {item.name}
              </option>
            ))}
          </Select>
        </Field>
        <Field label="Label" className="cal-field">
          <Select size="sm" value={label} onChange={(event) => update({ label: event.target.value })}>
            <option value="">All labels</option>
            {labels.map((name) => (
              <option key={name} value={name}>
                {name}
              </option>
            ))}
          </Select>
        </Field>
      </div>
      <p className="cal-legend">
        <span className="cal-legend-item">
          <span className="cal-swatch cal-swatch-freeze" aria-hidden="true" /> Freeze
        </span>
        <span className="cal-legend-item">
          <span className="cal-swatch cal-swatch-window" aria-hidden="true" /> Change window
        </span>
        <span className="cal-legend-item">
          <span className="cal-dot" data-tone="ok" aria-hidden="true" /> Run
        </span>
        <span className="cal-legend-item">
          <span className="cal-dot" aria-hidden="true" /> Scheduled
        </span>
      </p>
      {truncated && <Note>Only part of this range is shown: narrow it with the filters or the week view.</Note>}
      {windowsTruncated && <Note>Only the first 1000 change window spans are shown.</Note>}
      {calendar.isPending && <Loading />}
      {calendar.isError && <ErrorState error={calendar.error} onRetry={() => void calendar.refetch()} />}
      {calendar.data && <CalendarGrid
          view={view}
          weeks={buildWeeks(view, anchor, calendar.data, now, weekStart)}
          weekHref={weekHref}
          canOpenWindows={me.admin}
          weekStart={weekStart}
        />}
      <SubscribePanel environment={environment} label={label} />
    </>
  )
}
