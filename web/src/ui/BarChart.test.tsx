import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { BarChart, visibleLabelIndexes } from './BarChart'

const series = [
  { key: 'succeeded', label: 'Succeeded', color: '#5B8DC9' },
  { key: 'failed', label: 'Failed', color: '#D03A26' },
  { key: 'other', label: 'Other', color: '#aaa' },
]

const days = [
  { label: '26 Nov', title: '26 November 2026', values: [{ key: 'succeeded', value: 3 }, { key: 'failed', value: 1 }, { key: 'other', value: 0 }] },
  { label: '27 Nov', title: '27 November 2026', values: [{ key: 'succeeded', value: 0 }, { key: 'failed', value: 0 }, { key: 'other', value: 0 }] },
  { label: '28 Nov', title: '28 November 2026', values: [{ key: 'succeeded', value: 17 }, { key: 'failed', value: 3 }, { key: 'other', value: 1 }] },
]

function show(data = days) {
  return render(<BarChart caption="Runs per day" days={data} series={series} height={200} />)
}

describe('BarChart', () => {
  it('sizes bars and grid lines as shares of the plot when no height is given, so it fits its panel', () => {
    const { container } = render(<BarChart caption="Runs per day" days={days} series={series} />)
    const plot = container.querySelector<HTMLElement>('.ui-chart-plot')!
    expect(plot.style.height).toBe('')
    expect(plot).toHaveClass('ui-chart-plot-fill')
    const day = screen.getByRole('button', { name: /^28 November 2026/ })
    const succeeded = day.querySelector<HTMLElement>('[data-series="succeeded"]')!
    expect(succeeded.style.height).toMatch(/%$/)
    expect(parseFloat(succeeded.style.height)).toBeCloseTo((17 / 21) * 100, 3)
    const grid = [...container.querySelectorAll<HTMLElement>('.ui-chart-grid')]
    expect(grid.at(-1)?.style.bottom).toBe('100%')
  })

  it('reads out the totals for the period until a day is focused', () => {
    show()
    expect(screen.getByText('3 days: 20 succeeded, 4 failed, 1 other')).toBeInTheDocument()
  })

  it('reads out a day when its button is focused and goes back when focus leaves', async () => {
    show()
    const button = screen.getByRole('button', { name: '26 November 2026: 3 succeeded, 1 failed, 0 other' })
    button.focus()
    expect(await screen.findByText('26 November 2026: 3 succeeded, 1 failed, 0 other', { selector: '[data-readout]' })).toBeInTheDocument()
    button.blur()
    expect(await screen.findByText('3 days: 20 succeeded, 4 failed, 1 other')).toBeInTheDocument()
  })

  it('reads out a day on hover', async () => {
    show()
    await userEvent.hover(screen.getByRole('button', { name: /^28 November 2026/ }))
    expect(screen.getByText('28 November 2026: 17 succeeded, 3 failed, 1 other', { selector: '[data-readout]' })).toBeInTheDocument()
  })

  it('draws no bar for a day with no runs', () => {
    show()
    const empty = screen.getByRole('button', { name: /^27 November 2026/ })
    expect(empty.querySelectorAll('[data-series]')).toHaveLength(0)
    const busy = screen.getByRole('button', { name: /^26 November 2026/ })
    expect(busy.querySelectorAll('[data-series]')).toHaveLength(2)
  })

  it('has a legend entry per series', () => {
    show()
    const legend = screen.getByRole('list', { name: 'Legend' })
    expect(within(legend).getAllByRole('listitem').map((item) => item.textContent)).toEqual(['Succeeded', 'Failed', 'Other'])
  })

  it('has whole-number ticks from zero to the largest day, at most five', () => {
    const { container } = show()
    const ticks = Array.from(container.querySelectorAll('[data-tick]')).map((tick) => tick.textContent)
    expect(ticks[0]).toBe('0')
    expect(ticks[ticks.length - 1]).toBe('21')
    expect(ticks.length).toBeLessThanOrEqual(5)
    ticks.forEach((tick) => expect(tick).toMatch(/^\d+$/))
  })

  it('has a hidden table with the same numbers as the chart', () => {
    show()
    const table = screen.getByRole('table', { name: 'Runs per day' })
    const rows = within(table).getAllByRole('row')
    expect(within(rows[0]!).getAllByRole('columnheader').map((cell) => cell.textContent)).toEqual(['Day', 'Succeeded', 'Failed', 'Other'])
    const cells = rows.slice(1).map((row) => [
      within(row).getByRole('rowheader').textContent,
      ...within(row).getAllByRole('cell').map((cell) => cell.textContent),
    ])
    expect(cells).toEqual([
      ['26 November 2026', '3', '1', '0'],
      ['27 November 2026', '0', '0', '0'],
      ['28 November 2026', '17', '3', '1'],
    ])
    expect(table.closest('.ui-visually-hidden')).not.toBeNull()
  })

  it('says what the caller puts in emptyText when there is nothing to draw', () => {
    render(<BarChart caption="Spend" days={days.map((day) => ({ ...day, values: [] }))} series={series} height={200} emptyText="No spend in this period" />)
    expect(screen.getByText('No spend in this period')).toBeInTheDocument()
    expect(screen.queryByText('No runs in this period')).not.toBeInTheDocument()
  })

  it('shows an empty state instead of bars when every day is zero', () => {
    const { container } = show(days.map((day) => ({ ...day, values: day.values.map((v) => ({ ...v, value: 0 })) })))
    expect(screen.getByText('No runs in this period')).toBeInTheDocument()
    expect(container.querySelectorAll('[data-series]')).toHaveLength(0)
    expect(Array.from(container.querySelectorAll('[data-tick]')).map((tick) => tick.textContent)).toEqual(['0'])
  })
})

describe('BarChart reference line and value format', () => {
  const dollars = (value: number) => `$${value.toFixed(2)}`
  const small = [
    { label: '1 Dec', title: '1 December 2026', values: [{ key: 'spent', value: 0.4 }] },
    { label: '2 Dec', title: '2 December 2026', values: [{ key: 'spent', value: 0.2 }] },
  ]
  const spent = [{ key: 'spent', label: 'Spent', color: '#5B8DC9' }]

  it('draws a dashed line at the reference value and names it in the legend', () => {
    const { container } = render(
      <BarChart caption="Spend" days={small} series={spent} height={200} reference={{ value: 0.3, label: 'Even pace' }} />,
    )
    const line = container.querySelector<HTMLElement>('[data-reference]')!
    expect(line).not.toBeNull()
    expect(parseFloat(line.style.bottom)).toBeCloseTo((0.3 / 0.4) * 100, 3)
    const legend = screen.getByRole('list', { name: 'Legend' })
    expect(within(legend).getAllByRole('listitem').map((item) => item.textContent)).toEqual(['Spent', 'Even pace'])
  })

  it('stretches the scale to a reference above every bar', () => {
    const { container } = render(
      <BarChart caption="Spend" days={small} series={spent} height={200} reference={{ value: 1, label: 'Even pace' }} />,
    )
    expect(container.querySelector<HTMLElement>('[data-reference]')!.style.bottom).toBe('100%')
    const bar = container.querySelector<HTMLElement>('[data-series="spent"]')!
    expect(parseFloat(bar.style.height)).toBeCloseTo(40, 3)
  })

  it('draws no reference line without the prop or when every day is empty', () => {
    const { container, rerender } = render(<BarChart caption="Spend" days={small} series={spent} height={200} />)
    expect(container.querySelector('[data-reference]')).toBeNull()
    const empty = small.map((day) => ({ ...day, values: [{ key: 'spent', value: 0 }] }))
    rerender(<BarChart caption="Spend" days={empty} series={spent} height={200} reference={{ value: 1, label: 'Even pace' }} />)
    expect(container.querySelector('[data-reference]')).toBeNull()
  })

  it('formats the ticks, the readout and the day labels, with fractional ticks', () => {
    const { container } = render(<BarChart caption="Spend" days={small} series={spent} height={200} formatValue={dollars} />)
    const ticks = Array.from(container.querySelectorAll('[data-tick]')).map((tick) => tick.textContent)
    expect(ticks).toEqual(['$0.00', '$0.10', '$0.20', '$0.30', '$0.40'])
    expect(screen.getByText('2 days: $0.60 spent')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '1 December 2026: $0.40 spent' })).toBeInTheDocument()
  })
})

describe('visibleLabelIndexes', () => {
  const sorted = (set: Set<number>) => Array.from(set).sort((a, b) => a - b)

  it('labels every day when each bar is wide enough for its label', () => {
    expect(sorted(visibleLabelIndexes(5, 60))).toEqual([0, 1, 2, 3, 4])
  })

  it('keeps the first and last day and leaves a label width between labels when bars are narrow', () => {
    const shown = sorted(visibleLabelIndexes(14, 20))
    expect(shown[0]).toBe(0)
    expect(shown[shown.length - 1]).toBe(13)
    shown.slice(1).forEach((index, position) => expect((index - shown[position]!) * 20).toBeGreaterThanOrEqual(48))
  })

  it('drops the grid label next to the first day rather than printing two labels over each other', () => {
    // 6 days, step 3: counted back from the end the grid is days 5 and 2, and day 2 would sit beside day 0
    expect(sorted(visibleLabelIndexes(6, 16))).toEqual([0, 5])
  })
})
