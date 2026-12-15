import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { calendarFixture } from '../../test/fixtures'
import type { CalendarResponse } from '../../api/types'
import {
  buildWeeks,
  dayKey,
  parseAnchor,
  rangeTitle,
  shiftAnchor,
  startOfWeek,
  visibleRange,
} from './calendarModel'

// The suite runs in a zone with a DST change, so a day that adds milliseconds instead of calendar days fails here.
const savedTZ = process.env.TZ
beforeAll(() => {
  process.env.TZ = 'Europe/Berlin'
})
afterAll(() => {
  if (savedTZ === undefined) delete process.env.TZ
  else process.env.TZ = savedTZ
})

// Dates are built with local constructors so the expectations hold in any time zone.
const pad = (n: number) => String(n).padStart(2, '0')
const clock = (d: Date) => `${pad(d.getHours())}:${pad(d.getMinutes())}`
const fixture = (): CalendarResponse => structuredClone(calendarFixture)
const dayOf = (weeks: ReturnType<typeof buildWeeks>, key: string) =>
  weeks.flatMap((w) => w.days).find((d) => d.key === key)

describe('dayKey', () => {
  it('pads the month and the day', () => {
    expect(dayKey(new Date(2026, 0, 5, 12))).toBe('2026-01-05')
  })
})

describe('startOfWeek', () => {
  it('returns the Monday six days before a Sunday', () => {
    const sunday = new Date(2026, 10, 29, 15)
    expect(startOfWeek(sunday, 'monday')).toEqual(new Date(2026, 10, 23))
  })

  it('returns the same day for a Monday', () => {
    expect(startOfWeek(new Date(2026, 10, 23, 9), 'monday')).toEqual(new Date(2026, 10, 23))
  })
})

describe('parseAnchor', () => {
  const now = new Date(2026, 10, 27, 15, 30)

  it('reads a date as local midnight', () => {
    expect(parseAnchor('2026-12-07', now)).toEqual(new Date(2026, 11, 7))
  })

  it('falls back to local midnight of now for a date that does not exist', () => {
    expect(parseAnchor('2026-02-30', now)).toEqual(new Date(2026, 10, 27))
  })

  it('falls back to local midnight of now when the value is missing', () => {
    expect(parseAnchor(null, now)).toEqual(new Date(2026, 10, 27))
  })
})

describe('visibleRange', () => {
  it('spans six Monday-first weeks for a month', () => {
    const { from, to } = visibleRange('month', new Date(2026, 10, 15), 'monday')
    expect(from).toEqual(new Date(2026, 9, 26))
    expect(to).toEqual(new Date(2026, 11, 7))
  })

  it('spans the Monday-first week of the anchor', () => {
    const { from, to } = visibleRange('week', new Date(2026, 10, 27), 'monday')
    expect(from).toEqual(new Date(2026, 10, 23))
    expect(to).toEqual(new Date(2026, 10, 30))
  })
})

describe('shiftAnchor', () => {
  it('moves a month to the 1st of the next month, even from the 31st', () => {
    expect(shiftAnchor('month', new Date(2026, 0, 31), 1)).toEqual(new Date(2026, 1, 1))
  })

  it('moves a month back to the 1st of the previous month', () => {
    expect(shiftAnchor('month', new Date(2026, 2, 15), -1)).toEqual(new Date(2026, 1, 1))
  })

  it('moves a week by seven days', () => {
    expect(shiftAnchor('week', new Date(2026, 10, 27), 1)).toEqual(new Date(2026, 11, 4))
    expect(shiftAnchor('week', new Date(2026, 10, 27), -1)).toEqual(new Date(2026, 10, 20))
  })
})

describe('rangeTitle', () => {
  it('names the month', () => {
    expect(rangeTitle('month', new Date(2026, 10, 27), 'monday')).toBe('November 2026')
  })

  it('spans the Monday to the Sunday of the week', () => {
    expect(rangeTitle('week', new Date(2026, 10, 27), 'monday')).toBe('23 Nov – 29 Nov 2026')
  })

  it('names the year of the Sunday when the week crosses a year', () => {
    expect(rangeTitle('week', new Date(2026, 11, 31), 'monday')).toBe('28 Dec – 3 Jan 2027')
  })
})

describe('buildWeeks', () => {
  const now = new Date(2026, 10, 27, 12)

  it('returns six weeks of seven days for a month, the first starting on Monday 26 Oct', () => {
    const weeks = buildWeeks('month', new Date(2026, 10, 27), fixture(), now, 'monday')
    expect(weeks).toHaveLength(6)
    weeks.forEach((w) => expect(w.days).toHaveLength(7))
    expect(weeks.map((w) => w.days[0]?.key)).toEqual(['2026-10-26', '2026-11-02', '2026-11-09', '2026-11-16', '2026-11-23', '2026-11-30'])
  })

  it('marks days outside the anchor month', () => {
    const weeks = buildWeeks('month', new Date(2026, 10, 27), fixture(), now, 'monday')
    expect(dayOf(weeks, '2026-10-26')?.inMonth).toBe(false)
    expect(dayOf(weeks, '2026-11-01')?.inMonth).toBe(true)
    expect(dayOf(weeks, '2026-12-01')?.inMonth).toBe(false)
  })

  it('marks exactly one day as today', () => {
    const weeks = buildWeeks('month', new Date(2026, 10, 27), fixture(), now, 'monday')
    const today = weeks.flatMap((w) => w.days).filter((d) => d.isToday)
    expect(today.map((d) => d.key)).toEqual(['2026-11-27'])
  })

  it('keeps every day at local midnight across the October time change', () => {
    const weeks = buildWeeks('month', new Date(2026, 9, 1), fixture(), now, 'monday')
    const days = weeks.flatMap((w) => w.days)
    expect(days.map((d) => d.key)).toEqual(days.map((_, i) => dayKey(new Date(2026, 8, 28 + i))))
    days.forEach((d) => expect(d.date.getHours()).toBe(0))
  })

  it('places each entry on its local day, sorted by time', () => {
    const weeks = buildWeeks('month', new Date(2026, 10, 27), fixture(), now, 'monday')
    const day = dayOf(weeks, '2026-11-26')
    expect(day?.entries.map((e) => e.key)).toEqual(['run-104'])
    const dec3 = dayOf(weeks, '2026-12-03')
    expect(dec3?.entries.map((e) => e.key)).toEqual([`occurrence-2-2026-12-03T21:00:00Z`])
  })

  it('describes a run entry with its link, label and local time', () => {
    const weeks = buildWeeks('month', new Date(2026, 10, 27), fixture(), now, 'monday')
    const run = dayOf(weeks, '2026-11-26')?.entries[0]
    const at = new Date('2026-11-26T19:00:05Z')
    expect(run).toMatchObject({
      kind: 'run',
      href: '/runs/104',
      time: clock(at),
      title: 'Backend and microservices',
      detail: 'hetzner-01',
      state: 'succeeded',
      label: `Run #104 Backend and microservices in hetzner-01, Succeeded at ${clock(at)}`,
    })
  })

  it('describes an occurrence entry with its schedule link', () => {
    const weeks = buildWeeks('month', new Date(2026, 10, 27), fixture(), now, 'monday')
    const occurrence = dayOf(weeks, '2026-11-30')?.entries[0]
    expect(occurrence).toMatchObject({ kind: 'occurrence', href: '/schedules/1', state: 'scheduled' })
  })

  it('sorts entries on the same day by time', () => {
    const data = fixture()
    const occurrence = {
      schedule_id: 1,
      name: 'Weekday evening backend',
      job_id: 'deploy-backend',
      job_title: 'Backend and microservices',
      environment: 'hetzner-01',
      label: 'dev',
      when: 'Mon–Fri at 20:00 · Berlin',
    }
    data.occurrences = [
      { ...occurrence, at: '2026-11-30T20:00:00Z' },
      { ...occurrence, schedule_id: 9, at: '2026-11-30T08:00:00Z' },
    ]
    data.runs = []
    const weeks = buildWeeks('month', new Date(2026, 10, 27), data, now, 'monday')
    const day = dayOf(weeks, '2026-11-30')
    expect(day?.entries.map((e) => e.key)).toEqual([
      'occurrence-9-2026-11-30T08:00:00Z',
      'occurrence-1-2026-11-30T20:00:00Z',
    ])
  })

  it('splits a freeze that spans weeks into one band per week', () => {
    const data = fixture()
    data.freezes = [
      {
        id: 1,
        environment: 'prod-01',
        label: 'prod',
        jobs: [],
        reason: 'Quarter-end change freeze',
        created_by_name: 'Dana Levi',
        active: true,
        starts_at: new Date(2026, 10, 26, 9).toISOString(),
        ends_at: new Date(2026, 10, 30, 18).toISOString(),
      },
    ]
    const weeks = buildWeeks('month', new Date(2026, 10, 27), data, now, 'monday')
    const bands = weeks.map((w) => w.bands.filter((b) => b.freezeId === 1)[0])
    const [before, after] = [bands[4], bands[5]]
    expect(before).toMatchObject({ startCol: 3, span: 4, continuesBefore: false, continuesAfter: true })
    expect(after).toMatchObject({ startCol: 0, span: 1, continuesBefore: true, continuesAfter: false })
  })

  it('labels an ended freeze band as ended', () => {
    const weeks = buildWeeks('month', new Date(2026, 10, 27), fixture(), now, 'monday')
    const band = weeks.flatMap((w) => w.bands).find((b) => b.freezeId === 2)
    expect(band?.label.endsWith(', ended')).toBe(true)
    expect(band?.href).toBe('/freezes')
  })

  it('returns one week of seven days in week view, all in the month', () => {
    const [week] = buildWeeks('week', new Date(2026, 10, 27), fixture(), now, 'monday')
    expect(week?.days).toHaveLength(7)
    expect(week?.days.every((d) => d.inMonth)).toBe(true)
    expect(buildWeeks('week', new Date(2026, 10, 27), fixture(), now, 'monday')).toHaveLength(1)
  })

  it('a freeze ending exactly at local midnight does not spill into the next day', () => {
    const data = fixture()
    data.freezes = [
      {
        id: 3,
        environment: 'prod-01',
        label: 'prod',
        jobs: [],
        reason: 'Midnight cutoff',
        created_by_name: 'Dana Levi',
        active: true,
        starts_at: new Date(2026, 10, 24, 10).toISOString(),
        ends_at: new Date(2026, 10, 26, 0).toISOString(),
      },
    ]
    const [week] = buildWeeks('week', new Date(2026, 10, 23), data, now, 'monday')
    expect(week?.bands).toHaveLength(1)
    expect(week?.bands[0]).toMatchObject({ startCol: 1, span: 2 })
  })

  it('places a change window on its Tuesday column in the week it falls in', () => {
    const data = fixture()
    const starts = new Date(2026, 10, 24, 9).toISOString()
    data.change_windows = [
      {
        window_id: 3,
        name: 'Patch window',
        environment: 'prod-01',
        label: '',
        description: 'Tue-Thu 09:00-16:00 Europe/Berlin',
        starts_at: starts,
        ends_at: new Date(2026, 10, 24, 16).toISOString(),
      },
    ]
    const weeks = buildWeeks('month', new Date(2026, 10, 27), data, now, 'monday')
    const week = weeks.find((w) => w.key === '2026-11-23')
    expect(week?.windowRows).toEqual([
      [
        {
          key: `window-3-${starts}-2026-11-23`,
          windowId: 3,
          title: 'Patch window',
          detail: 'prod-01',
          startCol: 1,
          span: 1,
          href: '/admin/change-windows',
          continuesBefore: false,
          continuesAfter: false,
          description: 'Tue-Thu 09:00-16:00 Europe/Berlin',
          time: '09:00-16:00',
          label: 'Change window: Patch window, prod-01, Tue 24 Nov 09:00-16:00',
        },
      ],
    ])
    expect(weeks.filter((w) => w.windowRows.length > 0)).toHaveLength(1)
  })

  it('names a label-scoped window by its label', () => {
    const data = fixture()
    data.change_windows = [
      {
        window_id: 4,
        name: 'Prod evenings',
        environment: '',
        label: 'prod',
        description: 'Mon 18:00-20:00 UTC',
        starts_at: new Date(2026, 10, 23, 18).toISOString(),
        ends_at: new Date(2026, 10, 23, 20).toISOString(),
      },
    ]
    const [week] = buildWeeks('week', new Date(2026, 10, 27), data, now, 'monday')
    expect(week?.windowRows.flat()[0]).toMatchObject({
      detail: 'label prod',
      label: 'Change window: Prod evenings, label prod, Mon 23 Nov 18:00-20:00',
    })
  })

  it('shows an end at local midnight of the next day as 24:00', () => {
    const data = fixture()
    data.change_windows = [
      {
        window_id: 6,
        name: 'Late window',
        environment: 'prod-01',
        label: '',
        description: 'Tue 22:00-24:00 Europe/Berlin',
        starts_at: new Date(2026, 10, 24, 22).toISOString(),
        ends_at: new Date(2026, 10, 25, 0).toISOString(),
      },
    ]
    const [week] = buildWeeks('week', new Date(2026, 10, 27), data, now, 'monday')
    expect(week?.windowRows.flat()[0]).toMatchObject({
      time: '22:00-24:00',
      label: 'Change window: Late window, prod-01, Tue 24 Nov 22:00-24:00',
    })
  })

  it('lays five single-day windows Monday to Friday in one row', () => {
    const data = fixture()
    data.change_windows = [0, 1, 2, 3, 4].map((offset) => ({
      window_id: 10 + offset,
      name: `Day ${offset}`,
      environment: 'prod-01',
      label: '',
      description: 'Mon-Fri 09:00-16:00 Europe/Berlin',
      starts_at: new Date(2026, 10, 23 + offset, 9).toISOString(),
      ends_at: new Date(2026, 10, 23 + offset, 16).toISOString(),
    }))
    const [week] = buildWeeks('week', new Date(2026, 10, 27), data, now, 'monday')
    expect(week?.windowRows).toHaveLength(1)
    expect(week?.windowRows[0]?.map((b) => [b.startCol, b.span])).toEqual([
      [0, 1],
      [1, 1],
      [2, 1],
      [3, 1],
      [4, 1],
    ])
  })

  it('puts two windows that overlap on Tuesday in two rows', () => {
    const data = fixture()
    const window = (id: number, startHour: number, endHour: number) => ({
      window_id: id,
      name: `Window ${id}`,
      environment: 'prod-01',
      label: '',
      description: 'Tue 09:00-16:00 Europe/Berlin',
      starts_at: new Date(2026, 10, 24, startHour).toISOString(),
      ends_at: new Date(2026, 10, 24, endHour).toISOString(),
    })
    data.change_windows = [window(1, 9, 16), window(2, 10, 12)]
    const [week] = buildWeeks('week', new Date(2026, 10, 27), data, now, 'monday')
    expect(week?.windowRows.map((row) => row.map((b) => b.windowId))).toEqual([[1], [2]])
  })

  it('splits a window that crosses local midnight into the two days it covers', () => {
    const data = fixture()
    data.change_windows = [
      {
        window_id: 5,
        name: 'Night window',
        environment: 'prod-01',
        label: '',
        description: 'Tue 23:00-01:00 Europe/Berlin',
        starts_at: new Date(2026, 10, 24, 23).toISOString(),
        ends_at: new Date(2026, 10, 25, 1).toISOString(),
      },
    ]
    const [week] = buildWeeks('week', new Date(2026, 10, 27), data, now, 'monday')
    expect(week?.windowRows.flat()).toHaveLength(1)
    expect(week?.windowRows.flat()[0]).toMatchObject({ startCol: 1, span: 2, continuesBefore: false, continuesAfter: false })
  })

  it('builds no window bands when the response has no change_windows field', () => {
    const weeks = buildWeeks('month', new Date(2026, 10, 27), fixture(), now, 'monday')
    expect(weeks.every((w) => w.windowRows.length === 0)).toBe(true)
  })

  it('sorts window bands by start, then by window id', () => {
    const data = fixture()
    const span = (id: number, hour: number) => ({
      window_id: id,
      name: `Window ${id}`,
      environment: 'prod-01',
      label: '',
      description: 'Wed',
      starts_at: new Date(2026, 10, 25, hour).toISOString(),
      ends_at: new Date(2026, 10, 25, hour + 1).toISOString(),
    })
    data.change_windows = [span(9, 14), span(7, 14), span(8, 9)]
    const [week] = buildWeeks('week', new Date(2026, 10, 27), data, now, 'monday')
    expect(week?.windowRows.flat().map((b) => b.windowId)).toEqual([8, 7, 9])
  })
})

describe('a Sunday-first week start', () => {
  const now = new Date(2026, 10, 27, 12)

  it('startOfWeek returns the Sunday on or before the date', () => {
    expect(startOfWeek(new Date(2026, 10, 27, 15), 'sunday')).toEqual(new Date(2026, 10, 22))
    expect(startOfWeek(new Date(2026, 10, 22, 9), 'sunday')).toEqual(new Date(2026, 10, 22))
  })

  it('visibleRange starts the month grid and the week on a Sunday', () => {
    const month = visibleRange('month', new Date(2026, 11, 15), 'sunday')
    expect(month.from).toEqual(new Date(2026, 10, 29))
    expect(month.to).toEqual(new Date(2027, 0, 10))
    const week = visibleRange('week', new Date(2026, 10, 27), 'sunday')
    expect(week.from).toEqual(new Date(2026, 10, 22))
    expect(week.to).toEqual(new Date(2026, 10, 29))
  })

  it('rangeTitle spans Sunday to Saturday', () => {
    expect(rangeTitle('week', new Date(2026, 10, 27), 'sunday')).toBe('22 Nov – 28 Nov 2026')
  })

  it('buildWeeks puts a Sunday in the first column of every row', () => {
    const weeks = buildWeeks('month', new Date(2026, 11, 15), fixture(), now, 'sunday')
    expect(weeks.map((w) => w.days[0]?.key)).toEqual(['2026-11-29', '2026-12-06', '2026-12-13', '2026-12-20', '2026-12-27', '2027-01-03'])
    expect(weeks.map((w) => w.key)).toEqual(weeks.map((w) => w.days[0]?.key))
    expect(weeks[0]?.days.map((d) => d.date.getDay())).toEqual([0, 1, 2, 3, 4, 5, 6])
  })
})
