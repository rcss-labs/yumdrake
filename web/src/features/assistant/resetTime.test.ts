import { describe, expect, it } from 'vitest'
import { resetClock, resetDate, resetIn } from './resetTime'

// The server sends the reset in the installation's zone, so the clock digits are read from the text, not shifted to the browser's zone.
describe('resetClock', () => {
  it('reads the local time of the installation', () => {
    expect(resetClock('2026-12-21T00:00:00+02:00')).toBe('00:00')
    expect(resetClock('2026-12-21T09:30:00-05:00')).toBe('09:30')
  })
})

describe('resetDate', () => {
  it('names the day the month resets in the installation zone', () => {
    expect(resetDate('2027-01-01T00:00:00+09:00')).toBe('January 1')
    expect(resetDate('2027-02-01T00:00:00-08:00')).toBe('February 1')
  })
})

describe('resetIn', () => {
  const at = '2026-12-21T00:00:00+02:00'
  const at0 = Date.parse('2026-12-20T14:02:00+02:00')
  it('says how long is left in hours and minutes', () => {
    expect(resetIn(at, at0)).toBe('9 h 58 m')
    expect(resetIn(at, Date.parse('2026-12-20T23:20:00+02:00'))).toBe('40 m')
  })

  it('is under a minute at the very end and never negative', () => {
    expect(resetIn(at, Date.parse('2026-12-20T23:59:40+02:00'))).toBe('1 m')
    expect(resetIn(at, Date.parse('2026-12-21T01:00:00+02:00'))).toBe('1 m')
  })
})
