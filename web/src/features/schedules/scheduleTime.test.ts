import { describe, expect, it } from 'vitest'
import { weekOrder, absoluteTime, daysInWords, daysText, initials, onceDateText, relativeIn, tzCity, upcomingRuns, zonedInstant, zonedParts } from './scheduleTime'

describe('zonedInstant', () => {
  it('reads a wall-clock time in the zone, winter and summer', () => {
    expect(zonedInstant('2026-12-03', '22:00', 'Europe/Berlin')).toBe('2026-12-03T21:00:00.000Z')
    expect(zonedInstant('2026-07-03', '22:00', 'Europe/Berlin')).toBe('2026-07-03T20:00:00.000Z')
    expect(zonedInstant('2026-12-03', '22:00', 'UTC')).toBe('2026-12-03T22:00:00.000Z')
  })

  it('lands at the first instant after a daylight-saving gap', () => {
    // 2026-03-29 02:30 does not exist in Berlin; the clock goes from 02:00 to 03:00 (01:00 UTC).
    expect(zonedInstant('2026-03-29', '02:30', 'Europe/Berlin')).toBe('2026-03-29T01:00:00.000Z')
  })

  it('takes the first occurrence of a time that happens twice', () => {
    // 2026-10-25 02:30 happens at 00:30Z (CEST) and again at 01:30Z (CET) in Berlin.
    expect(zonedInstant('2026-10-25', '02:30', 'Europe/Berlin')).toBe('2026-10-25T00:30:00.000Z')
  })

  it('gives nothing for an unreadable date or time', () => {
    expect(zonedInstant('', '22:00', 'UTC')).toBe('')
    expect(zonedInstant('2026-12-03', '', 'UTC')).toBe('')
  })

  it('round-trips through zonedParts', () => {
    expect(zonedParts('2026-12-03T21:00:00Z', 'Europe/Berlin')).toEqual({ date: '2026-12-03', time: '22:00' })
  })
})

const at = (iso: string) => Date.parse(iso)

describe('daysText and daysInWords', () => {
  it('names the common sets and lists the rest, Sunday first', () => {
    expect(daysText([0, 1, 2, 3, 4, 5, 6])).toBe('Every day')
    expect(daysText([4, 3, 2, 1, 0])).toBe('Sun–Thu')
    expect(daysText([1, 2, 3, 4, 5])).toBe('Mon–Fri')
    expect(daysText([3, 0])).toBe('Sun, Wed')
  })

  it('lists the days from the first day of the week, and names Sun–Thu and Mon–Fri on either', () => {
    expect(daysText([3, 0, 1], 'monday')).toBe('Mon, Wed, Sun')
    expect(daysText([3, 0, 1], 'sunday')).toBe('Sun, Mon, Wed')
    expect(daysText([0, 1, 2, 3, 4], 'monday')).toBe('Sun–Thu')
    expect(daysText([5, 4, 3, 2, 1], 'monday')).toBe('Mon–Fri')
    expect(daysText([0, 1, 2, 3, 4, 5, 6], 'monday')).toBe('Every day')
    expect(daysInWords([0, 3], 'monday')).toBe('Wednesday, Sunday')
  })

  it('orders the seven weekdays from the first day of the week', () => {
    expect(weekOrder('sunday')).toEqual([0, 1, 2, 3, 4, 5, 6])
    expect(weekOrder('monday')).toEqual([1, 2, 3, 4, 5, 6, 0])
  })

  it('spells the days out for screen readers', () => {
    expect(daysInWords([3, 0])).toBe('Sunday, Wednesday')
    expect(daysInWords([0, 1, 2, 3, 4, 5, 6])).toBe('Every day')
  })
})

describe('relativeIn', () => {
  const now = at('2026-12-03T09:00:00Z')
  it('counts minutes, then hours, then days', () => {
    expect(relativeIn('2026-12-03T09:12:00Z', now)).toBe('in 12 min')
    expect(relativeIn('2026-12-03T20:00:00Z', now)).toBe('in 11h')
    expect(relativeIn('2026-12-03T20:30:00Z', now)).toBe('in 11h 30m')
    expect(relativeIn('2026-12-04T14:00:00Z', now)).toBe('tomorrow')
    expect(relativeIn('2026-12-06T09:00:00Z', now)).toBe('in 3 days')
  })

  it('counts days on the calendar of the given zone, not in blocks of 24 hours', () => {
    // 6 days and 13 hours ahead, but the sixth calendar day after today.
    expect(relativeIn('2026-12-09T21:00:00Z', now)).toBe('in 6 days')
    // 38 hours ahead is tomorrow's date in UTC, but two dates ahead in Jerusalem.
    expect(relativeIn('2026-12-04T23:30:00Z', at('2026-12-03T09:00:00Z'))).toBe('tomorrow')
    expect(relativeIn('2026-12-04T23:30:00Z', at('2026-12-03T09:00:00Z'), 'Asia/Jerusalem')).toBe('in 2 days')
  })

  it('says now for a time that has already come', () => {
    expect(relativeIn('2026-12-03T08:59:00Z', now)).toBe('now')
  })
})

describe('absoluteTime, onceDateText and tzCity', () => {
  it('writes the instant in the given zone', () => {
    expect(absoluteTime('2026-12-02T18:00:00Z', 'Asia/Jerusalem')).toBe('Wed 2 Dec · 20:00')
    expect(absoluteTime('2026-12-02T23:30:00Z', 'UTC')).toBe('Wed 2 Dec · 23:30')
    expect(onceDateText('2026-12-03T21:00:00Z', 'Europe/Berlin')).toBe('Thu 3 Dec')
    expect(tzCity('America/Los_Angeles')).toBe('Los Angeles')
    expect(tzCity('UTC')).toBe('UTC')
  })
})

describe('initials', () => {
  it('takes the first letters of the first two words', () => {
    expect(initials('Dana Levi')).toBe('DL')
    expect(initials('Platform team lead')).toBe('PT')
    expect(initials('madonna')).toBe('M')
    expect(initials('')).toBe('?')
  })
})

describe('upcomingRuns', () => {
  const weekly = { kind: 'weekly' as const, weekdays: [0, 3], time: '20:00', onceAt: null, timezone: 'Asia/Jerusalem' }

  it('lists the next weekly times in the schedule zone, skipping what has passed today', () => {
    // Thu 3 Dec 2026 09:00 in Jerusalem (07:00Z). Sunday 6 Dec, Wednesday 9 Dec, Sunday 13 Dec at 20:00 (+02:00).
    expect(upcomingRuns(weekly, at('2026-12-03T07:00:00Z'), 3)).toEqual(['2026-12-06T18:00:00.000Z', '2026-12-09T18:00:00.000Z', '2026-12-13T18:00:00.000Z'])
    // Wednesday 9 Dec 20:30 has passed the day's time, so the next is Sunday.
    expect(upcomingRuns(weekly, at('2026-12-09T18:30:00Z'), 1)).toEqual(['2026-12-13T18:00:00.000Z'])
  })

  it('includes today when its time is still ahead', () => {
    expect(upcomingRuns({ ...weekly, weekdays: [4] }, at('2026-12-03T07:00:00Z'), 1)).toEqual(['2026-12-03T18:00:00.000Z'])
  })

  it('follows the zone, not the browser, for which day it is', () => {
    // 23:30Z on Wed 2 Dec is already Thu 3 Dec 01:30 in Jerusalem.
    expect(upcomingRuns({ ...weekly, weekdays: [3] }, at('2026-12-02T23:30:00Z'), 1)).toEqual(['2026-12-09T18:00:00.000Z'])
  })

  it('gives a one-off only while it is ahead, and nothing without a day', () => {
    const once = { kind: 'once' as const, weekdays: [], time: '', onceAt: '2026-12-04T12:00:00.000Z', timezone: 'UTC' }
    expect(upcomingRuns(once, at('2026-12-03T09:00:00Z'), 3)).toEqual(['2026-12-04T12:00:00.000Z'])
    expect(upcomingRuns(once, at('2026-12-05T09:00:00Z'), 3)).toEqual([])
    expect(upcomingRuns({ ...weekly, weekdays: [] }, at('2026-12-03T07:00:00Z'), 3)).toEqual([])
  })
})
