import { render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import { assistantUsageFixture, emptyUsageFixture } from '../../test/assistantUsageFixtures'
import { AssistantOverviewTab } from './AssistantOverviewTab'

const noop = () => {}

function renderTab(usage = assistantUsageFixture) {
  return render(
    <MemoryRouter>
      <AssistantOverviewTab usage={usage} onOpenActivity={noop} />
    </MemoryRouter>,
  )
}

const tile = (label: string) => {
  const found = Array.from(document.querySelectorAll('.ui-tile-label')).find((element) => element.textContent === label)
  return found!.closest('.ui-tile') as HTMLElement
}

describe('AssistantOverviewTab', () => {
  it('shows the summary figures', () => {
    renderTab()
    expect(within(tile('Spent')).getByText('$41.80')).toBeInTheDocument()
    expect(within(tile('Spent')).getByText('of $150.00 cap')).toBeInTheDocument()
    expect(within(tile('Spent')).getByText('On pace for $117.80 by the end of the month (79% of the cap).')).toBeInTheDocument()
    expect(within(tile('Answers')).getByText('1,268')).toBeInTheDocument()
    expect(within(tile('Answers')).getByText('92% finished')).toBeInTheDocument()
    expect(within(tile('Active people')).getByText('3')).toBeInTheDocument()
    expect(within(tile('Active people')).getByText('of 5')).toBeInTheDocument()
    expect(within(tile('Cost per answer')).getByText('$0.033')).toBeInTheDocument()
    expect(within(tile('Cost per answer')).getByText('11,900 units on average')).toBeInTheDocument()
    expect(within(tile('Answer time')).getByText('6.4 s')).toBeInTheDocument()
    expect(within(tile('Answer time')).getByText('median · 90% under 18 s')).toBeInTheDocument()
  })

  it('leaves out the projection when there is none', () => {
    renderTab({ ...assistantUsageFixture, projected_usd: null })
    expect(screen.queryByText(/On pace for/)).not.toBeInTheDocument()
  })

  it('names the spend chart and the even pace for the cap in a month', () => {
    renderTab()
    expect(screen.getByRole('group', { name: 'Spend per day' })).toBeInTheDocument()
    const chart = screen.getByRole('group', { name: 'Spend per day' })
    expect(within(chart).getByText('Even pace for the cap: $4.84 a day')).toBeInTheDocument()
    expect(chart.querySelector('[data-reference]')).not.toBeNull()
  })

  it('skips the pace line outside a month', () => {
    renderTab({ ...assistantUsageFixture, period: { key: '7d', from: '2026-12-05', to: '2026-12-11' } })
    expect(screen.queryByText(/Even pace for the cap/)).not.toBeInTheDocument()
    expect(screen.getByRole('group', { name: 'Spend per day' }).querySelector('[data-reference]')).toBeNull()
  })

  it('lists what people ask with answers and cost', () => {
    renderTab()
    const section = screen.getByRole('region', { name: 'What people ask' })
    expect(within(section).getByText('Explain a failed run')).toBeInTheDocument()
    expect(within(section).getByText('312 · $22.40')).toBeInTheDocument()
    expect(within(section).getByText('744 · $13.10')).toBeInTheDocument()
  })

  it('shows how answers ended, with a table and no row for open when 0', () => {
    renderTab()
    const section = screen.getByRole('region', { name: 'How answers ended' })
    const finished = within(section).getByText('Finished').closest('tr') as HTMLElement
    expect(within(finished).getByText('1,171')).toBeInTheDocument()
    expect(within(finished).getByText('92.4%')).toBeInTheDocument()
    expect(within(section).getByText('Over a limit').closest('tr')).toHaveTextContent('19')
    expect(within(section).getByText('Over a limit').closest('tr')).toHaveTextContent('1.5%')
    expect(within(section).queryByText('Still answering')).not.toBeInTheDocument()
    expect(within(section).getByRole('img', { name: /1,171 finished/ })).toBeInTheDocument()
  })

  it('shows the suggestions used', () => {
    renderTab()
    const section = screen.getByRole('region', { name: 'Suggested actions' })
    expect(within(section).getByText('87 of 212 suggestions were used (41%). Every use is in the audit log.')).toBeInTheDocument()
    expect(within(section).getByText('Start a run').closest('li')).toHaveTextContent('41 of 96')
  })

  it('shows what the assistant read and links to the audit log', () => {
    renderTab()
    const section = screen.getByRole('region', { name: 'What the assistant read' })
    expect(within(section).getByText('4,912 reads, each in the audit log as assistant.read.')).toBeInTheDocument()
    expect(within(section).getByText('Run logs').closest('tr')).toHaveTextContent('2,140')
    expect(within(section).queryByText('Other')).not.toBeInTheDocument()
    expect(within(section).getByRole('link', { name: 'Open the audit log' })).toHaveAttribute('href', '/admin/audit')
  })

  it('shows only the empty state for a period with no answers', () => {
    renderTab(emptyUsageFixture)
    expect(screen.getByRole('heading', { name: 'Nobody has used the assistant in this period.' })).toBeInTheDocument()
    expect(screen.queryByText('Answers')).not.toBeInTheDocument()
    expect(screen.queryByText(/NaN|Infinity/)).not.toBeInTheDocument()
  })

  it('treats a zero cap as no cap: no cap text, no meter, a pace without a percentage', () => {
    renderTab({ ...assistantUsageFixture, monthly_cap_usd: 0 })
    const spent = tile('Spent')
    expect(document.body).not.toHaveTextContent(/NaN|Infinity/)
    expect(spent).not.toHaveTextContent(/cap/)
    expect(spent.querySelector('.aov-meter')).toBeNull()
    expect(within(spent).getByText('On pace for $117.80 by the end of the month.')).toBeInTheDocument()
  })

  it('shows the cap and the meter only for a calendar month', () => {
    renderTab({ ...assistantUsageFixture, projected_usd: null, period: { key: '30d', from: '2026-11-12', to: '2026-12-11' } })
    const spent = tile('Spent')
    expect(within(spent).getByText('$41.80')).toBeInTheDocument()
    expect(spent).not.toHaveTextContent(/cap/)
    expect(spent.querySelector('.aov-meter')).toBeNull()
  })

  it('writes dollar amounts with thousands separators and costs per answer with three decimals', () => {
    renderTab({ ...assistantUsageFixture, monthly_cap_usd: 1500, totals: { ...assistantUsageFixture.totals, cost_usd: 1234.5 } })
    expect(within(tile('Spent')).getByText('$1,234.50')).toBeInTheDocument()
    expect(within(tile('Spent')).getByText('of $1,500.00 cap')).toBeInTheDocument()
  })
})
