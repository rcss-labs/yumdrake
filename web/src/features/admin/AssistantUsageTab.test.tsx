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

async function renderTab(usage: AssistantUsageView = assistantUsageFixture) {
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
    <AssistantUsageTab usage={usage} period="this_month" onOpenActivity={onOpenActivity} onOpenSettings={onOpenSettings} />,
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

  it('loads the first person by default and another when selected', async () => {
    const { requested, user } = await renderTab()
    await waitFor(() => expect(requested).toEqual(['/api/v1/admin/assistant/usage/people/11?period=this_month']))
    await user.click(screen.getByRole('button', { name: 'Noa Ben-David' }))
    await waitFor(() => expect(requested).toContain('/api/v1/admin/assistant/usage/people/12?period=this_month'))
    expect(screen.getByRole('heading', { name: 'Noa Ben-David' })).toBeInTheDocument()
  })

  it('marks used-today bars: full at 100%, warning from 75%', async () => {
    await renderTab({
      ...assistantUsageFixture,
      people: assistantUsageFixture.people.map((person) =>
        person.user_id === 11 ? { ...person, units_today: 150000 } : person,
      ),
    })
    expect(screen.getByRole('meter', { name: 'Noa Ben-David: used today' })).toHaveClass('usage-bar-full')
    expect(screen.getByRole('meter', { name: 'Dana Levi: used today' })).toHaveClass('usage-bar-warn')
    expect(screen.getByRole('meter', { name: 'Maya Cohen: used today' })).not.toHaveClass('usage-bar-warn')
    expect(screen.getByRole('meter', { name: 'Maya Cohen: used today' })).not.toHaveClass('usage-bar-full')
  })

  it('says how many granted people have not used the assistant', async () => {
    await renderTab()
    expect(screen.getByText(U.usage.notUsed(2))).toBeInTheDocument()
  })

  it('switches to groups, fetches the first group and shows the groups note', async () => {
    const { requested, user } = await renderTab()
    await user.click(screen.getByRole('button', { name: U.usage.byGroup }))
    const table = screen.getByRole('table', { name: U.usage.group })
    const onCall = within(table).getByRole('button', { name: 'On-call' }).closest('tr') as HTMLElement
    expect(within(onCall).getByText(U.usage.activeOf(2, 3))).toBeInTheDocument()
    expect(within(onCall).getByText('86%')).toBeInTheDocument()
    expect(within(onCall).getByText('$18.00')).toBeInTheDocument()
    expect(within(onCall).getByText('Explain a failed run')).toBeInTheDocument()
    expect(screen.getByText(U.usage.groupsNote)).toBeInTheDocument()
    expect(screen.queryByText(U.usage.notUsed(2))).not.toBeInTheDocument()
    await waitFor(() => expect(requested).toContain('/api/v1/admin/assistant/usage/groups/21?period=this_month'))
    await user.click(within(table).getByRole('button', { name: 'Web' }))
    await waitFor(() => expect(requested).toContain('/api/v1/admin/assistant/usage/groups/22?period=this_month'))
    const groupChart = await screen.findByRole('group', { name: U.usage.perDayGroup })
    expect(groupChart.querySelector('[data-reference]')).toBeNull()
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

  it('splits a person answers by task', async () => {
    await renderTab()
    const list = await screen.findByRole('list', { name: U.usage.whatTheyAsk })
    expect(within(list).getByText(/Explain a failed run/)).toBeInTheDocument()
    expect(within(list).getByText(/71%/)).toBeInTheDocument()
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
