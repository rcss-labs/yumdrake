import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { assistantUsageFixture, emptyUsageFixture } from '../../test/assistantUsageFixtures'
import type { AssistantUsageView } from '../../api/types'
import { AssistantOverviewTab } from './AssistantOverviewTab'
import type { OpenActivity } from './assistantTabs'

function renderTab(usage: AssistantUsageView | 'loading' = assistantUsageFixture, onOpenActivity: OpenActivity = () => {}) {
  return render(
    <MemoryRouter>
      <AssistantOverviewTab usage={usage === 'loading' ? undefined : usage} onOpenActivity={onOpenActivity} />
    </MemoryRouter>,
  )
}

const tile = (label: string) => {
  const found = Array.from(document.querySelectorAll('.ui-tile-label')).find((element) => element.textContent === label)
  return found!.closest('.ui-tile') as HTMLElement
}

describe('AssistantOverviewTab', () => {
  it('shows the five summary tiles with the figures of the usage answer', () => {
    renderTab()
    expect(within(tile('Spent')).getByText('$41.80')).toBeInTheDocument()
    expect(within(tile('Answers')).getByText('1,268')).toBeInTheDocument()
    expect(within(tile('Answers')).getByText('92% finished · 115 a day')).toBeInTheDocument()
    expect(within(tile('Active people')).getByText('3')).toBeInTheDocument()
    expect(within(tile('Active people')).getByText('of 5')).toBeInTheDocument()
    expect(within(tile('Cost per answer')).getByText('$0.033')).toBeInTheDocument()
    expect(within(tile('Answer time')).getByText('6.4 s')).toBeInTheDocument()
    expect(within(tile('Answer time')).getByText('median · 90% under 18 s')).toBeInTheDocument()
  })

  it('measures the spend against the monthly cap and says where the month is heading', () => {
    renderTab()
    const spent = tile('Spent')
    const meter = within(spent).getByRole('meter', { name: 'Spent against the monthly cap' })
    expect(meter).toHaveAttribute('aria-valuenow', '41.8')
    expect(meter).toHaveAttribute('aria-valuemax', '150')
    expect(within(spent).getByText('28% of the $150.00 cap · on pace for $117.80')).toBeInTheDocument()
  })

  it('leaves out the projection when there is none', () => {
    renderTab({ ...assistantUsageFixture, projected_usd: null })
    expect(within(tile('Spent')).getByText('28% of the $150.00 cap')).toBeInTheDocument()
    expect(screen.queryByText(/on pace for/i)).not.toBeInTheDocument()
  })

  it('splits the cost per answer between the fast and the deep model', () => {
    renderTab()
    const costTile = tile('Cost per answer')
    // deep: $35.50 over 440 answers; fast: $6.30 over 828
    expect(within(costTile).getByText('Fast $0.008 · Deep $0.081')).toBeInTheDocument()
  })

  it('treats a zero cap as no cap: no meter, no gauge, a pace without a percentage', () => {
    renderTab({ ...assistantUsageFixture, monthly_cap_usd: 0 })
    const spent = tile('Spent')
    expect(document.body).not.toHaveTextContent(/NaN|Infinity/)
    expect(within(spent).queryByRole('meter')).not.toBeInTheDocument()
    expect(spent).not.toHaveTextContent(/cap/)
    expect(within(spent).getByText('On pace for $117.80 by the end of the month')).toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'Month budget' })).not.toBeInTheDocument()
  })

  it('shows the budget gauge for a calendar month with spent, projected and what is left', () => {
    renderTab()
    const budget = screen.getByRole('region', { name: 'Month budget' })
    expect(within(budget).getByRole('img', { name: 'Month budget: 28% spent, 79% projected' })).toBeInTheDocument()
    expect(within(budget).getByText('Projected by month end').closest('div')).toHaveTextContent('$117.80')
    expect(within(budget).getByText('Left to spend').closest('div')).toHaveTextContent('$108.20')
  })

  it('hides the cap, the meter and the gauge for a period that is not a month', () => {
    renderTab({ ...assistantUsageFixture, projected_usd: null, period: { key: '30d', from: '2026-11-12', to: '2026-12-11' } })
    const spent = tile('Spent')
    expect(within(spent).getByText('$41.80')).toBeInTheDocument()
    expect(spent).not.toHaveTextContent(/cap/)
    expect(within(spent).queryByRole('meter')).not.toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'Month budget' })).not.toBeInTheDocument()
  })

  it('names the spend chart and the even pace for the cap in a month, and skips the pace elsewhere', () => {
    const { unmount } = renderTab()
    const chart = screen.getByRole('group', { name: 'Spend per day' })
    expect(within(chart).getByText('Even pace for the cap: $4.84 a day')).toBeInTheDocument()
    expect(chart.querySelector('[data-reference]')).not.toBeNull()
    unmount()
    renderTab({ ...assistantUsageFixture, period: { key: '7d', from: '2026-12-05', to: '2026-12-11' } })
    expect(screen.getByRole('group', { name: 'Spend per day' }).querySelector('[data-reference]')).toBeNull()
  })

  it('lists what people ask with answers, cost and share', () => {
    renderTab()
    const section = screen.getByRole('region', { name: 'What people ask' })
    expect(within(section).getByText('Explain a failed run').closest('li')).toHaveTextContent('312 · $22.40 · 25%')
    expect(within(section).getByText('Question').closest('li')).toHaveTextContent('744 · $13.10 · 59%')
  })

  it('draws how answers ended as a donut whose legend rows open Activity with that outcome', async () => {
    const onOpenActivity = vi.fn()
    renderTab(assistantUsageFixture, onOpenActivity)
    const section = screen.getByRole('region', { name: 'How answers ended' })
    expect(within(section).getByRole('img', { name: /How answers ended: .*Finished 1,171 · 92\.4%/ })).toBeInTheDocument()
    expect(within(section).queryByRole('button', { name: /Still answering/ })).not.toBeInTheDocument()
    await userEvent.click(within(section).getByRole('button', { name: /Error/ }))
    expect(onOpenActivity).toHaveBeenCalledWith({ outcome: 'error' })
  })

  it('lists both models in the spend donut with cost, answers and share', () => {
    renderTab()
    const section = screen.getByRole('region', { name: 'Spend by model' })
    const deep = within(section).getByText(/Deep · claude-sonnet-5-5/).closest('li')!
    expect(deep).toHaveTextContent('440 answers')
    expect(deep).toHaveTextContent('$35.50 · 85%')
    const fast = within(section).getByText(/Fast · claude-haiku-5-5/).closest('li')!
    expect(fast).toHaveTextContent('828 answers')
    expect(fast).toHaveTextContent('$6.30 · 15%')
  })

  it('shows the suggested actions as a funnel of offered, opened and confirmed', () => {
    renderTab()
    const section = screen.getByRole('region', { name: 'Suggested actions' })
    expect(within(section).getByText('Offered').closest('li')).toHaveTextContent('212')
    expect(within(section).getByText('Opened').closest('li')).toHaveTextContent('145')
    expect(within(section).getByText('Confirmed').closest('li')).toHaveTextContent('87')
    expect(within(section).getByText('Start a run').closest('li')).toHaveTextContent('41 of 96')
  })

  it('shows what the assistant read and links to the audit log', () => {
    renderTab()
    const section = screen.getByRole('region', { name: 'What the assistant read' })
    expect(within(section).getByText('4,912 reads, each in the audit log as assistant.read.')).toBeInTheDocument()
    expect(within(section).getByText('Run logs').closest('li')).toHaveTextContent('2,140')
    expect(within(section).queryByText('Other')).not.toBeInTheDocument()
    expect(within(section).getByRole('link', { name: 'Open the audit log' })).toHaveAttribute('href', '/admin/audit')
  })

  it('shows only the empty state for a period with no answers', () => {
    renderTab(emptyUsageFixture)
    expect(screen.getByRole('heading', { name: 'Nobody has used the assistant in this period.' })).toBeInTheDocument()
    expect(screen.queryByText('Answers')).not.toBeInTheDocument()
    expect(screen.queryByText(/NaN|Infinity/)).not.toBeInTheDocument()
  })

  it('holds the place of every card while the usage answer is loading', () => {
    renderTab('loading')
    const busy = document.querySelector('[aria-busy="true"]')
    expect(busy).not.toBeNull()
    expect(busy!.querySelectorAll('.aov-skeleton-card').length).toBeGreaterThanOrEqual(8)
    expect(screen.queryByText(/NaN|Infinity|\$0\.00/)).not.toBeInTheDocument()
  })

  it('writes dollar amounts with thousands separators', () => {
    renderTab({ ...assistantUsageFixture, monthly_cap_usd: 1500, totals: { ...assistantUsageFixture.totals, cost_usd: 1234.5 } })
    expect(within(tile('Spent')).getByText('$1,234.50')).toBeInTheDocument()
    expect(within(tile('Spent')).getByText(/of the \$1,500\.00 cap/)).toBeInTheDocument()
  })
})
