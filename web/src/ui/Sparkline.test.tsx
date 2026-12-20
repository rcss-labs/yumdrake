import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { Sparkline } from './Sparkline'

describe('Sparkline', () => {
  it('is hidden from assistive tech without a label', () => {
    const { container } = render(<Sparkline values={[1, 3, 2]} />)
    expect(container.querySelector('svg')).toHaveAttribute('aria-hidden', 'true')
    expect(screen.queryByRole('img')).not.toBeInTheDocument()
  })

  it('is an image when it has a label', () => {
    render(<Sparkline values={[1, 3, 2]} label="Answers a day" />)
    expect(screen.getByRole('img', { name: 'Answers a day' })).toBeInTheDocument()
  })

  it('draws a line through every value', () => {
    const { container } = render(<Sparkline values={[1, 3, 2]} />)
    expect(container.querySelector('polyline')!.getAttribute('points')!.trim().split(' ')).toHaveLength(3)
  })

  it('does not crash on empty or single-value data', () => {
    const { container, rerender } = render(<Sparkline values={[]} />)
    expect(container.querySelector('polyline')).toBeNull()
    rerender(<Sparkline values={[4]} />)
    expect(container.querySelector('svg')).not.toBeNull()
  })
})
