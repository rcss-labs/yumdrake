import { describe, expect, it } from 'vitest'
import { zonedInstant, zonedParts } from './scheduleTime'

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
