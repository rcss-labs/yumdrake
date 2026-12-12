import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderApp } from '../../test/render'
import { calendarFeedUrl, failNext, mockState, requests } from '../../test/server'
import { SubscribePanel } from './SubscribePanel'

const createRequests = () => requests.filter((request) => request.method === 'POST' && request.path === '/api/v1/calendar/feed')
const linkInput = () => screen.queryByRole('textbox', { name: 'Calendar link' })

function stubClipboard(writeText: ReturnType<typeof vi.fn>) {
  Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
}

function haveLink(overrides: Partial<{ created_at: string; last_used_at: string | null }> = {}) {
  mockState().calendarFeed = { exists: true, created_at: '2026-11-20T10:00:00Z', last_used_at: null, ...overrides }
}

afterEach(() => {
  vi.restoreAllMocks()
  Reflect.deleteProperty(navigator, 'clipboard')
})

describe('the Subscribe panel', () => {
  it('offers to make a link, then shows it', async () => {
    renderApp(<SubscribePanel environment="" label="" />)
    expect(await screen.findByText('You have no calendar link yet.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Make a link' }))
    expect(await screen.findByRole('textbox', { name: 'Calendar link' })).toHaveValue(calendarFeedUrl)
  })

  it('shows the link with the page filters it was made under', async () => {
    renderApp(<SubscribePanel environment="hetzner-01" label="production" />)
    await userEvent.click(await screen.findByRole('button', { name: 'Make a link' }))
    expect(await screen.findByRole('textbox', { name: 'Calendar link' })).toHaveValue(
      `${calendarFeedUrl}?environment=hetzner-01&label=production`,
    )
  })

  it('copies the shown link to the clipboard and says so', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    stubClipboard(writeText)
    renderApp(<SubscribePanel environment="hetzner-01" label="production" />)
    await userEvent.click(await screen.findByRole('button', { name: 'Make a link' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Copy link' }))
    expect(writeText).toHaveBeenCalledWith(`${calendarFeedUrl}?environment=hetzner-01&label=production`)
    expect(await screen.findByRole('status')).toHaveTextContent('Copied')
  })

  it('says when copying failed', async () => {
    stubClipboard(vi.fn().mockRejectedValue(new Error('denied')))
    renderApp(<SubscribePanel environment="" label="" />)
    await userEvent.click(await screen.findByRole('button', { name: 'Make a link' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Copy link' }))
    expect(await screen.findByRole('status')).toHaveTextContent('Copy failed — select the link and copy it')
  })

  it('shows when an existing link was made and that it was never fetched, without showing it', async () => {
    haveLink()
    renderApp(<SubscribePanel environment="" label="" />)
    expect(await screen.findByText(/Your link was made on/)).toBeInTheDocument()
    expect(screen.getByText(/never fetched yet/)).toBeInTheDocument()
    expect(linkInput()).not.toBeInTheDocument()
  })

  it('makes no new link when replacing an existing one is declined', async () => {
    haveLink()
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false)
    renderApp(<SubscribePanel environment="" label="" />)
    await userEvent.click(await screen.findByRole('button', { name: 'Make a new link' }))
    await waitFor(() => expect(confirm).toHaveBeenCalledWith('Make a new link? The old one stops working.'))
    expect(createRequests()).toEqual([])
    expect(linkInput()).not.toBeInTheDocument()
  })

  it('makes a new link and shows it when replacing is confirmed', async () => {
    haveLink()
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    renderApp(<SubscribePanel environment="" label="" />)
    await userEvent.click(await screen.findByRole('button', { name: 'Make a new link' }))
    expect(await screen.findByRole('textbox', { name: 'Calendar link' })).toHaveValue(calendarFeedUrl)
  })

  it('turns the link off after confirmation, dropping a link shown in this session', async () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    renderApp(<SubscribePanel environment="" label="" />)
    await userEvent.click(await screen.findByRole('button', { name: 'Make a link' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Turn off link' }))
    expect(confirm).toHaveBeenCalledWith('Turn off your calendar link? Calendars subscribed to it stop updating.')
    expect(await screen.findByText('You have no calendar link yet.')).toBeInTheDocument()
    expect(linkInput()).not.toBeInTheDocument()
  })

  it('still shows the new link when reading the link status fails afterwards', async () => {
    renderApp(<SubscribePanel environment="" label="" />)
    await screen.findByText('You have no calendar link yet.')
    failNext('GET', '/api/v1/calendar/feed', 500, 'internal', 'The status is unavailable')
    await userEvent.click(screen.getByRole('button', { name: 'Make a link' }))
    expect(await screen.findByRole('textbox', { name: 'Calendar link' })).toHaveValue(calendarFeedUrl)
  })

  it('shows the error when making a link fails', async () => {
    failNext('POST', '/api/v1/calendar/feed', 500, 'internal', 'The database is busy')
    renderApp(<SubscribePanel environment="" label="" />)
    await userEvent.click(await screen.findByRole('button', { name: 'Make a link' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('The database is busy')
  })
})
