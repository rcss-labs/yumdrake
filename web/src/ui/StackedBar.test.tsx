import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { StackedBar } from './StackedBar'

const segments = [
  { key: 'a', label: 'Run logs', value: 3, color: 'var(--accent)' },
  { key: 'b', label: 'Other', value: 1, color: 'var(--mute)' },
]

describe('StackedBar', () => {
  it('sizes segments in proportion to their values', () => {
    const { container } = render(<StackedBar segments={segments} />)
    const parts = container.querySelectorAll<HTMLElement>('.ui-stacked-seg')
    expect(parts).toHaveLength(2)
    expect(parts[0]!.style.flexGrow).toBe('3')
    expect(parts[1]!.style.flexGrow).toBe('1')
  })

  it('is hidden from assistive tech without a label', () => {
    const { container } = render(<StackedBar segments={segments} />)
    expect(container.firstElementChild).toHaveAttribute('aria-hidden', 'true')
  })

  it('is an image with a label', () => {
    render(<StackedBar segments={segments} label="What the assistant read" />)
    expect(screen.getByRole('img', { name: 'What the assistant read' })).toBeInTheDocument()
  })

  it('does not crash on empty data', () => {
    const { container } = render(<StackedBar segments={[]} />)
    expect(container.querySelectorAll('.ui-stacked-seg')).toHaveLength(0)
  })
})
