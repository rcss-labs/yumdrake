import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { Donut, type DonutSegment } from './Donut'

const segments: DonutSegment[] = [
  { key: 'done', label: 'Finished', value: 388, color: 'var(--ok)' },
  { key: 'error', label: 'Error', value: 9, color: 'var(--bad)' },
]

const [first, second] = segments as [DonutSegment, DonutSegment]

describe('Donut', () => {
  it('has an accessible name and one legend row per segment with label and value', () => {
    render(<Donut label="How answers ended" segments={segments} />)
    expect(screen.getByRole('img', { name: /How answers ended/ })).toBeInTheDocument()
    expect(screen.getByText('Finished')).toBeInTheDocument()
    expect(screen.getByText('388')).toBeInTheDocument()
    expect(screen.getByText('Error')).toBeInTheDocument()
    expect(screen.getByText('9')).toBeInTheDocument()
  })

  it('makes a row with onSelect a button that calls it', async () => {
    const onSelect = vi.fn()
    render(<Donut label="Outcomes" segments={[{ ...first, onSelect }, second]} />)
    await userEvent.click(screen.getByRole('button', { name: /Finished/ }))
    expect(onSelect).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole('button', { name: /Error/ })).not.toBeInTheDocument()
  })

  it('draws the empty ring when the total is zero', () => {
    const { container } = render(<Donut label="Spend" segments={[{ ...first, value: 0 }]} />)
    expect(container.querySelector('.ui-donut-empty')).not.toBeNull()
    expect(container.querySelectorAll('.ui-donut-seg')).toHaveLength(0)
  })

  it('uses the formatter for the legend values', () => {
    render(<Donut label="Spend" segments={segments} formatValue={(v) => `$${v}`} />)
    expect(screen.getByText('$388')).toBeInTheDocument()
  })
})
