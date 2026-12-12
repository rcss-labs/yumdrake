import { describe, expect, it } from 'vitest'
import { feedLink } from './queries'

const url = 'https://yumdrake.example/api/v1/ical/token.ics'

describe('feedLink', () => {
  it('returns the URL unchanged when neither filter is set', () => {
    expect(feedLink(url, '', '')).toBe(url)
  })

  it('adds only the environment when only it is set', () => {
    expect(feedLink(url, 'hetzner-01', '')).toBe(`${url}?environment=hetzner-01`)
  })

  it('adds only the label when only it is set', () => {
    expect(feedLink(url, '', 'production')).toBe(`${url}?label=production`)
  })

  it('adds both filters, environment first', () => {
    expect(feedLink(url, 'hetzner-01', 'production')).toBe(`${url}?environment=hetzner-01&label=production`)
  })

  it('encodes values that contain spaces and ampersands', () => {
    expect(feedLink(url, 'a b', 'x&y')).toBe(`${url}?environment=a+b&label=x%26y`)
  })
})
