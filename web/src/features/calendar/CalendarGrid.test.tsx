import { render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import type { CalendarBand, CalendarDay, CalendarEntry, CalendarWeek, WindowBand } from './calendarModel'
import { CalendarGrid } from './CalendarGrid'

const weekHref = (dayKey: string) => `/calendar?view=week&date=${dayKey}`

function keyOf(date: Date): string {
  return [date.getFullYear(), String(date.getMonth() + 1).padStart(2, '0'), String(date.getDate()).padStart(2, '0')].join('-')
}

function entry(id: number, at: string, overrides: Partial<CalendarEntry> = {}): CalendarEntry {
  return {
    key: `run-${id}`,
    kind: 'run',
    at,
    time: at.slice(11, 16),
    title: `Job ${id}`,
    detail: 'hetzner-01',
    href: `/runs/${id}`,
    state: 'succeeded',
    label: `Run #${id} Job ${id} in hetzner-01, Succeeded at ${at.slice(11, 16)}`,
    ...overrides,
  }
}

function day(date: Date, overrides: Partial<CalendarDay> = {}): CalendarDay {
  return { date, key: keyOf(date), inMonth: true, isToday: false, entries: [], ...overrides }
}

function week(
  monday: Date,
  bands: CalendarBand[] = [],
  dayOverrides: Partial<CalendarDay>[] = [],
  windowRows: WindowBand[][] = [],
): CalendarWeek {
  const days = Array.from({ length: 7 }, (_, index) => {
    const date = new Date(monday.getFullYear(), monday.getMonth(), monday.getDate() + index)
    return day(date, dayOverrides[index])
  })
  return { key: keyOf(monday), days, bands, windowRows }
}

function renderGrid(props: Partial<Parameters<typeof CalendarGrid>[0]> & { weeks: CalendarWeek[] }) {
  return render(
    <MemoryRouter>
      <CalendarGrid view="month" weekHref={weekHref} canOpenWindows weekStart="monday" {...props} />
    </MemoryRouter>,
  )
}

describe('CalendarGrid', () => {
  it('heads the columns Sunday to Saturday when weeks start on Sunday', () => {
    renderGrid({ weeks: [week(new Date(2026, 10, 22))], weekStart: 'sunday' })
    const headers = screen.getAllByRole('columnheader').map((header) => header.textContent)
    expect(headers).toEqual(['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'])
  })

  it('heads the columns Monday to Sunday when weeks start on Monday', () => {
    renderGrid({ weeks: [week(new Date(2026, 10, 23))], weekStart: 'monday' })
    const headers = screen.getAllByRole('columnheader').map((header) => header.textContent)
    expect(headers).toEqual(['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'])
  })

  it('draws one row of days for each week', () => {
    const { container } = renderGrid({
      weeks: [week(new Date(2026, 10, 23)), week(new Date(2026, 10, 30))],
    })
    expect(container.querySelectorAll('tr.cal-days')).toHaveLength(2)
  })

  it('splits a freeze band across the day columns it covers', () => {
    const band: CalendarBand = {
      key: 'freeze-7-2026-11-23',
      freezeId: 7,
      title: 'Quarter-end change freeze',
      detail: 'prod-01',
      startCol: 2,
      span: 3,
      active: true,
      href: '/freezes',
      continuesBefore: false,
      continuesAfter: false,
      label: 'Freeze: Quarter-end change freeze, prod-01',
    }
    const { container } = renderGrid({ weeks: [week(new Date(2026, 10, 23), [band])] })
    const cells = container.querySelectorAll('tr.cal-band-row td')
    expect(Array.from(cells, (cell) => cell.getAttribute('colspan'))).toEqual(['2', '3', '2'])
    const link = screen.getByRole('link', { name: 'Freeze: Quarter-end change freeze, prod-01' })
    expect(link).toHaveAttribute('href', '/freezes')
    expect(link).not.toHaveClass('cal-band-ended')
  })

  it('marks an ended band', () => {
    const band: CalendarBand = {
      key: 'freeze-8-2026-11-23',
      freezeId: 8,
      title: 'Hotfix hold',
      detail: 'dev-01',
      startCol: 0,
      span: 7,
      active: false,
      href: '/freezes',
      continuesBefore: false,
      continuesAfter: false,
      label: 'Freeze: Hotfix hold, dev-01, ended',
    }
    renderGrid({ weeks: [week(new Date(2026, 10, 23), [band])] })
    expect(screen.getByRole('link', { name: 'Freeze: Hotfix hold, dev-01, ended' })).toHaveClass('cal-band-ended')
  })

  it('links each entry by its label and its href', () => {
    const entries = [entry(104, '2026-11-23T10:00:00.000Z')]
    renderGrid({ weeks: [week(new Date(2026, 10, 23), [], [{ entries }])] })
    const link = screen.getByRole('link', { name: 'Run #104 Job 104 in hetzner-01, Succeeded at 10:00' })
    expect(link).toHaveAttribute('href', '/runs/104')
  })

  it('shows three entries and a more link to the week in a month cell', () => {
    const entries = [1, 2, 3, 4, 5].map((id) => entry(id, `2026-11-23T0${id}:00:00.000Z`))
    renderGrid({ view: 'month', weeks: [week(new Date(2026, 10, 23), [], [{ entries }])] })
    const dayCell = screen.getByRole('cell', { name: 'Mon 23 Nov' })
    expect(within(dayCell).getAllByRole('link', { name: /^Run #/ })).toHaveLength(3)
    const more = within(dayCell).getByRole('link', { name: '2 more on Mon 23 Nov' })
    expect(more).toHaveAttribute('href', weekHref('2026-11-23'))
  })

  it('shows every entry and no more link in the week view', () => {
    const entries = [1, 2, 3, 4, 5].map((id) => entry(id, `2026-11-23T0${id}:00:00.000Z`))
    renderGrid({ view: 'week', weeks: [week(new Date(2026, 10, 23), [], [{ entries }])] })
    expect(screen.getAllByRole('link', { name: /^Run #/ })).toHaveLength(5)
    expect(screen.queryByRole('link', { name: /more$/ })).not.toBeInTheDocument()
  })

  it('marks days outside the month and today', () => {
    const weeks = [
      week(new Date(2026, 9, 26), [], [{ inMonth: false }]),
      week(new Date(2026, 10, 23), [], [{ isToday: true }]),
    ]
    renderGrid({ weeks })
    expect(screen.getByRole('cell', { name: 'Mon 26 Oct' })).toHaveClass('cal-out')
    expect(screen.getByRole('cell', { name: 'Mon 23 Nov' })).toHaveClass('cal-today')
    expect(screen.getByRole('cell', { name: 'Tue 24 Nov' })).not.toHaveClass('cal-today')
  })

  it('renders a change window band with its accessible name, link, class and tooltip', () => {
    const band = windowBand({ windowId: 3, startCol: 1 })
    renderGrid({ weeks: [week(new Date(2026, 10, 23), [], [], [[band]])] })
    const link = screen.getByRole('link', { name: 'Change window: Patch window, prod-01, Tue 24 Nov 09:00-16:00' })
    expect(link).toHaveAttribute('href', '/admin/change-windows')
    expect(link).toHaveClass('cal-band', 'cal-band-window')
    expect(link).toHaveAttribute('title', 'Tue-Thu 09:00-16:00 Europe/Berlin, 09:00-16:00')
    expect(link).toHaveTextContent('Patch window · prod-01')
  })

  it('draws the window spans of a row as bands in one table row', () => {
    const bands = [0, 1, 2, 3, 4].map((col) => windowBand({ windowId: 20 + col, startCol: col, key: `window-${col}` }))
    const { container } = renderGrid({ weeks: [week(new Date(2026, 10, 23), [], [], [bands])] })
    expect(container.querySelectorAll('tr.cal-band-row')).toHaveLength(1)
    expect(screen.getAllByRole('link', { name: /^Change window: / })).toHaveLength(5)
  })

  it('gives a window band no link when the viewer cannot open the change windows page', () => {
    const band = windowBand({ windowId: 3, startCol: 1 })
    renderGrid({ weeks: [week(new Date(2026, 10, 23), [], [], [[band]])], canOpenWindows: false })
    expect(screen.queryByRole('link', { name: /^Change window: / })).not.toBeInTheDocument()
    const note = screen.getByRole('note', { name: 'Change window: Patch window, prod-01, Tue 24 Nov 09:00-16:00' })
    expect(note).toHaveClass('cal-band', 'cal-band-window')
    expect(note).toHaveTextContent('Patch window · prod-01')
  })
})

function windowBand(overrides: Partial<WindowBand>): WindowBand {
  return {
    key: 'window-3-2026-11-24T08:00:00.000Z-2026-11-23',
    windowId: 3,
    title: 'Patch window',
    detail: 'prod-01',
    startCol: 0,
    span: 1,
    href: '/admin/change-windows',
    continuesBefore: false,
    continuesAfter: false,
    description: 'Tue-Thu 09:00-16:00 Europe/Berlin',
    time: '09:00-16:00',
    label: 'Change window: Patch window, prod-01, Tue 24 Nov 09:00-16:00',
    ...overrides,
  }
}
