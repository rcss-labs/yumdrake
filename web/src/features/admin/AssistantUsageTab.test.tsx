import { screen, waitFor, waitForElementToBeRemoved, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it, vi } from 'vitest'
import type { AssistantUsageView } from '../../api/types'
import { renderApp } from '../../test/render'
import { server } from '../../test/server'
import { assistantUsageFixture, emptyUsageFixture, groupUsageFixture, personUsageFixture } from '../../test/assistantUsageFixtures'
import { AssistantUsageTab } from './AssistantUsageTab'
import { U } from './assistantUsageStrings'

async function renderTab(usage: AssistantUsageView | 'loading' = assistantUsageFixture) {
  const requested: string[] = []
  server.use(
    http.get('/api/v1/admin/assistant/usage/people/:id', ({ request }) => {
      const url = new URL(request.url)
      requested.push(url.pathname + url.search)
      return HttpResponse.json(personUsageFixture)
    }),
    http.get('/api/v1/admin/assistant/usage/groups/:id', ({ request }) => {
      const url = new URL(request.url)
      requested.push(url.pathname + url.search)
      return HttpResponse.json(groupUsageFixture)
    }),
  )
  const onOpenActivity = vi.fn()
  const onOpenSettings = vi.fn()
  renderApp(
    <AssistantUsageTab usage={usage === 'loading' ? undefined : usage} period="this_month" onOpenActivity={onOpenActivity} onOpenSettings={onOpenSettings} />,
  )
  await waitForElementToBeRemoved(() => screen.queryByText('Loading your session'))
  return { requested, onOpenActivity, onOpenSettings, user: userEvent.setup() }
}

describe('AssistantUsageTab', () => {
  it('shows the people table first, with each person share of the spend', async () => {
    await renderTab()
    const table = screen.getByRole('table', { name: U.usage.person })
    const dana = within(table).getByRole('button', { name: 'Dana Levi' }).closest('tr') as HTMLElement
    expect(within(dana).getByText('On-call, Platform')).toBeInTheDocument()
    expect(within(dana).getByText('$20.10')).toBeInTheDocument()
    expect(within(dana).getByText('48%')).toBeInTheDocument()
    const maya = within(table).getByRole('button', { name: 'Maya Cohen' }).closest('tr') as HTMLElement
    expect(within(maya).getByText('14%')).toBeInTheDocument()
    expect(within(maya).getByText(U.usage.never)).toBeInTheDocument()
    expect(await screen.findByRole('group', { name: U.usage.perDayAgainstLimit })).toBeInTheDocument()
  })

  it('filters people by group and sorts them by a column header', async () => {
    const { user } = await renderTab()
    const table = () => screen.getByRole('table', { name: U.usage.person })
    const people = () => within(table()).getAllByRole('row').slice(1).map((row) => within(row).getByRole('button').textContent?.replace(/^[A-Z]{2}/, ''))
    expect(people()).toEqual(['Dana Levi', 'Noa Ben-David', 'Maya Cohen'])
    await user.click(within(screen.getByRole('group', { name: 'Filter and sort' })).getByRole('button', { name: 'Group' }))
    await user.click(within(screen.getByRole('dialog', { name: 'Group' })).getByRole('checkbox', { name: /^Web/ }))
    expect(people()).toEqual(['Maya Cohen'])
    await user.keyboard('{Escape}')
    await user.click(screen.getByRole('button', { name: 'Reset' }))
    await user.click(within(table()).getByRole('button', { name: U.usage.person }))
    expect(people()).toEqual(['Dana Levi', 'Maya Cohen', 'Noa Ben-David'])
  })

  it('loads the first person by default and another when selected', async () => {
    const { requested, user } = await renderTab()
    await waitFor(() => expect(requested).toEqual(['/api/v1/admin/assistant/usage/people/11?period=this_month']))
    await user.click(screen.getByRole('button', { name: 'Noa Ben-David' }))
    await waitFor(() => expect(requested).toContain('/api/v1/admin/assistant/usage/people/12?period=this_month'))
    expect(screen.getByRole('heading', { name: 'Noa Ben-David' })).toBeInTheDocument()
  })

  it('shows the details of the first person the filter leaves, never one it hides', async () => {
    const { requested, user } = await renderTab()
    await waitFor(() => expect(screen.getByRole('heading', { name: 'Dana Levi' })).toBeInTheDocument())
    await user.click(within(screen.getByRole('group', { name: 'Filter and sort' })).getByRole('button', { name: 'Group' }))
    await user.click(within(screen.getByRole('dialog', { name: 'Group' })).getByRole('checkbox', { name: /^Web/ }))
    await user.keyboard('{Escape}')
    expect(await screen.findByRole('heading', { name: 'Maya Cohen' })).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Dana Levi' })).not.toBeInTheDocument()
    await waitFor(() => expect(requested.at(-1)).toMatch(/usage\/people\/\d+\?/))
    expect(requested.at(-1)).not.toContain('/people/11?')
    await user.type(screen.getByRole('searchbox', { name: 'Search people' }), 'nobody-here')
    expect(await screen.findByText('No people match')).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Maya Cohen' })).not.toBeInTheDocument()
    expect(screen.getByRole('searchbox', { name: 'Search people' })).toBeInTheDocument()
  })

  it('measures used-today against the daily limit: full at 100%, warning from 80%', async () => {
    await renderTab({
      ...assistantUsageFixture,
      people: assistantUsageFixture.people.map((person) =>
        person.user_id === 11 ? { ...person, units_today: 170000 } : person,
      ),
    })
    const noa = screen.getByRole('meter', { name: 'Noa Ben-David: used today' })
    expect(noa).toHaveAttribute('aria-valuenow', '200000')
    expect(noa).toHaveAttribute('data-tone', 'bad')
    expect(screen.getByRole('meter', { name: 'Dana Levi: used today' })).toHaveAttribute('data-tone', 'warn')
    expect(screen.getByRole('meter', { name: 'Maya Cohen: used today' })).toHaveAttribute('data-tone', 'ok')
  })

  it('says how many granted people have not used the assistant', async () => {
    await renderTab()
    expect(screen.getByText(U.usage.notUsed(2))).toBeInTheDocument()
  })

  it('switches to group cards that show the share of spend, the spend and who uses it', async () => {
    const { requested, user } = await renderTab()
    await user.click(screen.getByRole('button', { name: U.usage.byGroup }))
    const onCall = screen.getByRole('button', { name: /On-call/ })
    expect(onCall).toHaveAttribute('aria-pressed', 'true')
    expect(within(onCall).getByText('86% of spend')).toBeInTheDocument()
    expect(within(onCall).getByText('$36.00')).toBeInTheDocument()
    expect(within(onCall).getByText('2 of 3 using it · $18.00 per active person')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Web/ })).toHaveAttribute('aria-pressed', 'false')
    expect(screen.getByText(U.usage.groupsNote)).toBeInTheDocument()
    expect(screen.queryByText(U.usage.notUsed(2))).not.toBeInTheDocument()
    await waitFor(() => expect(requested).toContain('/api/v1/admin/assistant/usage/groups/21?period=this_month'))
    await user.click(screen.getByRole('button', { name: /Web/ }))
    await waitFor(() => expect(requested).toContain('/api/v1/admin/assistant/usage/groups/22?period=this_month'))
    expect(screen.getByRole('button', { name: /Web/ })).toHaveAttribute('aria-pressed', 'true')
    const groupChart = await screen.findByRole('group', { name: U.usage.perDayGroup })
    expect(groupChart.querySelector('[data-reference]')).toBeNull()
    expect(screen.getByRole('heading', { name: U.usage.groupChart('Web') })).toBeInTheDocument()
  })

  it('draws the daily limit as a reference line on a person chart', async () => {
    await renderTab()
    const chart = await screen.findByRole('group', { name: U.usage.perDayAgainstLimit })
    expect(chart.querySelector('[data-reference]')).not.toBeNull()
    const limit = assistantUsageFixture.daily_limit_units.toLocaleString('en-US')
    expect(within(within(chart).getByRole('list', { name: 'Legend' })).getByText(`Daily limit ${limit}`)).toBeInTheDocument()
  })

  it('splits a group spend by member', async () => {
    const { user } = await renderTab()
    await user.click(screen.getByRole('button', { name: U.usage.byGroup }))
    const list = await screen.findByRole('list', { name: U.usage.membersSpend })
    // member_costs: Dana 20.1 and Noa 15.9 of the group's 36.0
    expect(within(list).getByText(/Dana Levi/)).toBeInTheDocument()
    expect(within(list).getByText(/56%/)).toBeInTheDocument()
  })

  it('shows the person card with their figures, busiest day and what they ask most about', async () => {
    await renderTab()
    const card = (await screen.findByRole('heading', { name: 'Dana Levi', level: 3 })).closest('section') as HTMLElement
    expect(within(card).getByText('On-call, Platform')).toBeInTheDocument()
    expect(within(card).getByText('600')).toBeInTheDocument()
    expect(within(card).getByText('$20.10')).toBeInTheDocument()
    // the busiest day of personUsageFixture is its 200,000-unit day
    await waitFor(() => expect(within(card).getByText('Busiest day').parentElement).toHaveTextContent('200,000'))
    const topics = within(card).getByRole('list', { name: U.usage.asksMostAboutShort })
    expect(within(topics).getByText('Explain a failed run')).toBeInTheDocument()
    expect(within(topics).getByText('Question')).toBeInTheDocument()
  })

  it('holds the place of the table and the person card while the usage answer is loading', async () => {
    await renderTab('loading')
    const busy = document.querySelector('[aria-busy="true"]')
    expect(busy).not.toBeNull()
    expect(busy!.querySelectorAll('.aov-skeleton-card').length).toBeGreaterThanOrEqual(2)
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
  })

  it('opens the person answers and the settings', async () => {
    const { onOpenActivity, onOpenSettings, user } = await renderTab()
    await user.click(screen.getByRole('button', { name: 'Noa Ben-David' }))
    await user.click(screen.getByRole('button', { name: U.usage.seeTheirAnswers }))
    expect(onOpenActivity).toHaveBeenCalledWith({ userId: 12 })
    await user.click(screen.getByRole('button', { name: U.usage.changeLimits }))
    expect(onOpenSettings).toHaveBeenCalled()
  })

  it('shows the empty state for a period with no answers, though the server still lists groups', async () => {
    expect(emptyUsageFixture.groups.length).toBeGreaterThan(0)
    await renderTab(emptyUsageFixture)
    expect(screen.getByText(U.usage.empty)).toBeInTheDocument()
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
  })

  it('marks the day that used exactly the limit as a full day', async () => {
    await renderTab()
    const chart = await screen.findByRole('group', { name: U.usage.perDayAgainstLimit })
    expect(chart.querySelectorAll('[data-series="full"]')).toHaveLength(1)
    expect(within(chart).getByRole('button', { name: /^11 December 2026/ }).querySelector('[data-series="full"]')).not.toBeNull()
  })

  it('points each name button at the detail panel and announces a change of person', async () => {
    const { user } = await renderTab()
    const panel = (await screen.findByRole('heading', { name: 'Dana Levi', level: 3 })).closest('section') as HTMLElement
    expect(panel).toHaveAttribute('aria-live', 'polite')
    const button = screen.getByRole('button', { name: 'Noa Ben-David' })
    expect(button).toHaveAttribute('aria-controls', panel.id)
    expect(panel.id).not.toBe('')
    await user.click(button)
    expect(within(panel).getByRole('heading', { name: 'Noa Ben-David' })).toBeInTheDocument()
  })

  it('uses the shared money style: separators and two decimals', async () => {
    await renderTab({ ...assistantUsageFixture, people: assistantUsageFixture.people.map((person) => ({ ...person, cost_usd: 1234.5 })) })
    expect(screen.getAllByText('$1,234.50').length).toBeGreaterThan(0)
  })
})
