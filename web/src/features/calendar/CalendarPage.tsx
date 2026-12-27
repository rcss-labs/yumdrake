import { useSearchParams } from 'react-router-dom'
import { useMe } from '../../auth/session'
import { useInventory } from '../admin/connectionsQueries'
import { Button, ErrorState, FilterBar, Loading, Note, PageHeader, Segmented, useListView, type ListField } from '../../ui'
import { CalendarGrid } from './CalendarGrid'
import { buildWeeks, dayKey, parseAnchor, rangeTitle, shiftAnchor, visibleRange, type CalendarView } from './calendarModel'
import { SubscribePanel } from './SubscribePanel'
import { useWeekStart } from '../settings/queries'
import { useCalendar } from './queries'
import { calendarRows, entryTypeLabels, keepChosen, withRows, type CalendarRow } from './calendarFilter'
import './calendar.css'

const viewOptions = [
  { value: 'month', label: 'Month' },
  { value: 'week', label: 'Week' },
]

/** The Calendar page: freezes as bands, schedule occurrences and runs as entries, filtered by environment and label. */
/** The server has already narrowed to a single choice, and knows more than the inventory this person may read. */
const severalOf = (chosen: string[]) => (chosen.length > 1 ? chosen : [])

export function CalendarPage() {
  const [params, setParams] = useSearchParams()
  const me = useMe()
  const weekStart = useWeekStart()
  const view: CalendarView = params.get('view') === 'week' ? 'week' : 'month'
  // The server narrows to one environment and one label. Both take several values here: the server is asked
  // only when exactly one is chosen, and the loaded entries are narrowed here when there are more.
  const chosenEnvironments = [...new Set(params.getAll('environment'))]
  const chosenLabels = [...new Set(params.getAll('label'))]
  const environment = chosenEnvironments.length === 1 ? chosenEnvironments[0]! : ''
  const label = chosenLabels.length === 1 ? chosenLabels[0]! : ''
  const now = new Date()
  const anchor = parseAnchor(params.get('date'), now)
  const { from, to } = visibleRange(view, anchor, weekStart)
  const calendar = useCalendar({
    from: from.toISOString(),
    to: to.toISOString(),
    environment,
    label,
  })
  const inventory = useInventory()
  const environments = inventory.data?.environments ?? []
  const labels = [...new Set(environments.map((item) => item.label))].sort()
  const loaded = calendar.data
  const rows = loaded ? keepChosen(calendarRows(loaded), severalOf(chosenEnvironments), severalOf(chosenLabels), inventory.isError ? null : environments) : []
  const jobTitles = new Map(
    rows.flatMap((row) =>
      row.source.type === 'run' || row.source.type === 'occurrence'
        ? [[row.source.value.job_id, row.source.value.job_title || row.source.value.job_id] as const]
        : [],
    ),
  )
  // Environment and label are narrowed above, so they have options and no values. No field sorts: the dates give the order.
  const fields: ListField<CalendarRow>[] = [
    { key: 'type', label: 'Type', values: (row) => row.type, valueLabel: (type) => entryTypeLabels[type] ?? type },
    { key: 'job', label: 'Job', values: (row) => row.jobs, valueLabel: (id) => jobTitles.get(id) ?? id, always: (row) => row.jobs.length === 0 },
    { key: 'environment', label: 'Environment', options: environments.map((item) => ({ value: item.name, label: item.name })) },
    { key: 'label', label: 'Label', options: labels.map((name) => ({ value: name, label: name })) },
  ]
  const list = useListView({ fields, defaultSort: { key: 'date', direction: 'asc' }, text: (row) => row.text })
  const shownRows = list.apply(rows)
  const otherFilters = list.view.q !== '' || Boolean(list.view.filters.type || list.view.filters.job)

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

  // A feed link follows one environment and one label, and no other filter: say so when the page shows more than that.
  const many = [chosenEnvironments.length > 1 && 'environments', chosenLabels.length > 1 && 'labels'].filter(Boolean)
  const feedNote =
    many.length > 0
      ? `A link follows one environment and one label. You chose several ${many.join(' and ')} here (${[chosenEnvironments.length > 1 && `${chosenEnvironments.length} environments`, chosenLabels.length > 1 && `${chosenLabels.length} labels`].filter(Boolean).join(', ')}), so this link does not narrow by ${many.length === 2 ? 'either' : many[0] === 'environments' ? 'environment' : 'label'}.`
      : otherFilters
        ? 'A link follows one environment and one label. The other filters, such as type and job, are not part of it.'
        : ''

  const truncated = calendar.data?.runs_truncated || calendar.data?.occurrences_truncated
  const windowsTruncated = calendar.data?.change_windows_truncated === true

  return (
    <>
      <PageHeader title="Calendar" lead="Freezes, change windows, schedules and runs in one place: check before you plan a release." />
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
      </div>
      <FilterBar list={list} rows={rows} shown={shownRows.length} noun={['entry', 'entries']} searchLabel="Search the calendar" />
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
      {calendar.data && list.filtered && shownRows.length === 0 && <Note>Nothing in this range matches the filters.</Note>}
      {calendar.isPending && <Loading />}
      {calendar.isError && <ErrorState error={calendar.error} onRetry={() => void calendar.refetch()} />}
      {calendar.data && (
        <CalendarGrid
          view={view}
          weeks={buildWeeks(view, anchor, withRows(calendar.data, shownRows), now, weekStart)}
          weekHref={weekHref}
          canOpenWindows={me.admin}
          weekStart={weekStart}
        />
      )}
      <SubscribePanel environment={environment} label={label} note={feedNote} />
    </>
  )
}
