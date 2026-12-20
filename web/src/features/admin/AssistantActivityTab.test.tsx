import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { delay, http, HttpResponse } from 'msw'
import { describe, expect, it, vi } from 'vitest'
import type { AssistantActivityItem, AssistantActivityView } from '../../api/types'
import { activityFixture, assistantUsageFixture } from '../../test/assistantUsageFixtures'
import { renderApp } from '../../test/render'
import { server } from '../../test/server'
import { chooseOption, selectedValue } from '../../test/select'
import type { ActivityTabProps } from './assistantTabs'
import { AssistantActivityTab } from './AssistantActivityTab'
import { U } from './assistantUsageStrings'

const activityPath = '/api/v1/admin/assistant/activity'

// Every activity request the tab sends, as the server saw it.
const activityUrls: URL[] = []

function serveActivity(view: AssistantActivityView = activityFixture) {
  activityUrls.length = 0
  server.use(
    http.get(activityPath, ({ request }) => {
      const url = new URL(request.url)
      activityUrls.push(url)
      if (url.searchParams.get('before') === 'cursor-2') {
        return HttpResponse.json({ items: [omer], next: '' })
      }
      return HttpResponse.json(view)
    }),
  )
}

const omer: AssistantActivityItem = {
  request_id: 'r4',
  user_id: 14,
  name: 'Omer Katz',
  started_at: '2026-12-09T09:12:00Z',
  ended_at: '2026-12-09T09:12:21Z',
  task: 'explain_failure',
  provider: 'anthropic',
  model: 'claude-sonnet-5-5',
  job_id: 77,
  reads: 17,
  units: 52400,
  cost_usd: 0.15,
  outcome: 'timeout',
  card_used: '',
}

function renderTab(overrides: Partial<ActivityTabProps> = {}) {
  const onFilterChange = vi.fn()
  const props: ActivityTabProps = {
    period: 'this_month',
    people: assistantUsageFixture.people,
    outcomes: assistantUsageFixture.outcomes,
    outcome: '',
    userId: 0,
    onFilterChange,
    ...overrides,
  }
  renderApp(<AssistantActivityTab {...props} />)
  return { onFilterChange }
}

describe('the assistant activity tab', () => {
  it('shows each answer with its person, what it was asked about, reads, units, cost, time, ending and action', async () => {
    serveActivity()
    renderTab()
    const table = await screen.findByRole('table', { name: 'Assistant activity' })
    const headers = within(table).getAllByRole('columnheader').map((header) => header.textContent)
    expect(headers).toEqual(['Started', 'Person', 'Asked about', 'Model', 'Reads', 'Units', 'Cost', 'Time', 'Ended', 'Action used'])

    const dana = within(table).getByText('Dana Levi').closest('tr')!
    expect(within(dana).getByText('Explain a failed run')).toBeInTheDocument()
    expect(within(dana).getByRole('link', { name: 'Run #4812' })).toHaveAttribute('href', '/runs/4812')
    expect(within(dana).getByText('38,200')).toBeInTheDocument()
    expect(within(dana).getByText('$0.110')).toBeInTheDocument()
    expect(within(dana).getByText('14s')).toBeInTheDocument()
    expect(within(dana).getByText('Finished')).toBeInTheDocument()
    expect(within(dana).getByText('Rerun failed steps')).toBeInTheDocument()

    const maya = within(table).getByText('Maya Cohen').closest('tr')!
    expect(within(maya).getByText('Question')).toBeInTheDocument()
    expect(within(maya).getByText('Still answering')).toBeInTheDocument()
    expect(within(maya).getByText('—', { selector: 'td:nth-child(8)' })).toBeInTheDocument()
    expect(within(maya).getByText('—', { selector: 'td:nth-child(10)' })).toBeInTheDocument()

    expect(screen.getByText(U.activity.privacyNote)).toBeInTheDocument()
  })

  it('names the model of each answer: Fast or Deep by its task, with the model beneath', async () => {
    serveActivity()
    renderTab()
    const table = await screen.findByRole('table', { name: 'Assistant activity' })
    const dana = within(table).getByText('Dana Levi').closest('tr')!
    expect(within(dana).getByText('Deep')).toBeInTheDocument()
    expect(within(dana).getByText('claude-sonnet-5-5')).toBeInTheDocument()
    const maya = within(table).getByText('Maya Cohen').closest('tr')!
    expect(within(maya).getByText('Fast')).toBeInTheDocument()
    expect(within(maya).getByText('claude-haiku-5-5')).toBeInTheDocument()
  })

  it('offers a chip per ending with the period counts, the chosen one pressed', async () => {
    serveActivity()
    renderTab({ outcome: 'error' })
    await screen.findByRole('table', { name: 'Assistant activity' })
    const chips = screen.getByRole('group', { name: 'Ended' })
    expect(within(chips).getByRole('button', { name: /^Error\s*38$/ })).toHaveAttribute('aria-pressed', 'true')
    expect(within(chips).getByRole('button', { name: /^Finished\s*1,171$/ })).toHaveAttribute('aria-pressed', 'false')
    expect(within(chips).getByRole('button', { name: /^All\s*1,268$/ })).toHaveAttribute('aria-pressed', 'false')
  })

  it('changes the ending with a chip and keeps the person', async () => {
    serveActivity()
    const { onFilterChange } = renderTab({ userId: 12 })
    await screen.findByRole('table', { name: 'Assistant activity' })
    await userEvent.click(screen.getByRole('button', { name: /^Error/ }))
    expect(onFilterChange).toHaveBeenLastCalledWith({ outcome: 'error', userId: 12 })
    await userEvent.click(screen.getByRole('button', { name: /^All/ }))
    expect(onFilterChange).toHaveBeenLastCalledWith({ outcome: '', userId: 12 })
  })

  it('hides the counts under a person filter, since they are for everyone', async () => {
    serveActivity()
    renderTab({ userId: 12 })
    await screen.findByRole('table', { name: 'Assistant activity' })
    const chips = screen.getByRole('group', { name: 'Ended' })
    expect(within(chips).getByRole('button', { name: 'Error' })).toBeInTheDocument()
    expect(chips).not.toHaveTextContent('1,171')
  })

  it('holds the place of the list while the first page is loading', async () => {
    server.use(
      http.get(activityPath, async () => {
        await delay(150)
        return HttpResponse.json(activityFixture)
      }),
    )
    renderTab()
    await screen.findByText('Loading answers')
    const busy = document.querySelector('[aria-busy="true"]')
    expect(busy).not.toBeNull()
    expect(busy!.querySelectorAll('.ap-skeleton').length).toBeGreaterThan(3)
  })

  it('links an answer about a job to the job page', async () => {
    serveActivity()
    renderTab()
    const table = await screen.findByRole('table', { name: 'Assistant activity' })
    await userEvent.click(screen.getByRole('button', { name: 'Show more' }))
    const omerRow = (await within(table).findByText('Omer Katz')).closest('tr')!
    expect(within(omerRow).getByRole('link', { name: 'Job #77' })).toHaveAttribute('href', '/jobs/77')
  })

  it('reports a change of the person and keeps the ended filter', async () => {
    serveActivity()
    const { onFilterChange } = renderTab({ outcome: 'done' })
    await screen.findByRole('table', { name: 'Assistant activity' })
    await chooseOption(userEvent, screen.getByLabelText('Person'), 'Noa Ben-David')
    expect(onFilterChange).toHaveBeenLastCalledWith({ outcome: 'done', userId: 12 })
  })

  it('keeps a person who is not in the list visible and clearable', async () => {
    serveActivity()
    const { onFilterChange } = renderTab({ userId: 99 })
    await screen.findByRole('table', { name: 'Assistant activity' })
    expect(selectedValue(screen.getByLabelText('Person'))).toBe('99')
    expect(screen.getByLabelText('Person')).toHaveTextContent(U.activity.unknownPerson(99))
    await chooseOption(userEvent, screen.getByLabelText('Person'), 'Everyone')
    expect(onFilterChange).toHaveBeenLastCalledWith({ outcome: '', userId: 0 })
  })

  it('writes the cost with three decimals so a cent is not rounded away', async () => {
    serveActivity({ ...activityFixture, items: [{ ...activityFixture.items[0]!, cost_usd: 0.004 }] })
    renderTab()
    const table = await screen.findByRole('table', { name: 'Assistant activity' })
    expect(within(table).getByText('$0.004')).toBeInTheDocument()
  })

  it('asks the API for the period, the ended filter and the person', async () => {
    serveActivity()
    renderTab({ outcome: 'error', userId: 12 })
    await screen.findByRole('table', { name: 'Assistant activity' })
    const first = activityUrls[0]!
    expect(first.searchParams.get('period')).toBe('this_month')
    expect(first.searchParams.get('outcome')).toBe('error')
    expect(first.searchParams.get('user')).toBe('12')
    expect(first.searchParams.get('limit')).toBe('50')
    expect(first.searchParams.has('before')).toBe(false)
    expect(screen.getByRole('button', { name: /^Error/ })).toHaveAttribute('aria-pressed', 'true')
    expect(selectedValue(screen.getByLabelText('Person'))).toBe('12')
  })

  it('shows more answers from the cursor of the last page and keeps the rows already shown', async () => {
    serveActivity()
    renderTab()
    const table = await screen.findByRole('table', { name: 'Assistant activity' })
    expect(within(table).getAllByRole('row')).toHaveLength(4)
    await userEvent.click(screen.getByRole('button', { name: 'Show more' }))
    await waitFor(() => expect(within(table).getAllByRole('row')).toHaveLength(5))
    expect(activityUrls[1]?.searchParams.get('before')).toBe('cursor-2')
    expect(within(table).getByText('Dana Levi')).toBeInTheDocument()
    expect(within(table).getByText('Omer Katz')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Show more' })).not.toBeInTheDocument()
  })

  it('links Export CSV to the CSV of the same filter, as a download', async () => {
    serveActivity()
    renderTab({ outcome: 'error', userId: 12 })
    await screen.findByRole('table', { name: 'Assistant activity' })
    const link = screen.getByRole('link', { name: 'Export CSV' })
    expect(link).toHaveAttribute('download')
    const href = new URL(link.getAttribute('href')!, 'http://localhost')
    expect(href.pathname).toBe('/api/v1/admin/assistant/activity.csv')
    expect(href.searchParams.get('period')).toBe('this_month')
    expect(href.searchParams.get('outcome')).toBe('error')
    expect(href.searchParams.get('user')).toBe('12')
  })

  it('names the tasks that are not chat questions: the palette and the weekly digest', async () => {
    serveActivity({
      items: [
        { ...omer, request_id: 'r5', task: 'palette_ask' },
        { ...omer, request_id: 'r6', user_id: 0, name: 'Weekly digests', task: 'weekly_digest' },
      ],
      next: '',
    })
    renderTab()
    expect(await screen.findByText('Fill the run form (palette)')).toBeInTheDocument()
    expect(screen.getByText('Weekly digest')).toBeInTheDocument()
  })

  it('says no answer matches when the filter leaves nothing', async () => {
    serveActivity({ items: [], next: '' })
    renderTab({ outcome: 'budget' })
    expect(await screen.findByText('No answers match.')).toBeInTheDocument()
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Show more' })).not.toBeInTheDocument()
  })
})
