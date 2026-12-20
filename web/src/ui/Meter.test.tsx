import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { Meter } from './Meter'

describe('Meter', () => {
  it('is a meter with min, max, now and a name', () => {
    render(<Meter label="Daily units" value={30} max={100} />)
    const meter = screen.getByRole('meter', { name: 'Daily units' })
    expect(meter).toHaveAttribute('aria-valuemin', '0')
    expect(meter).toHaveAttribute('aria-valuemax', '100')
    expect(meter).toHaveAttribute('aria-valuenow', '30')
  })

  it('changes tone at 80% and at 100%', () => {
    const { rerender } = render(<Meter label="m" value={79} max={100} />)
    expect(screen.getByRole('meter')).toHaveAttribute('data-tone', 'ok')
    rerender(<Meter label="m" value={80} max={100} />)
    expect(screen.getByRole('meter')).toHaveAttribute('data-tone', 'warn')
    rerender(<Meter label="m" value={100} max={100} />)
    expect(screen.getByRole('meter')).toHaveAttribute('data-tone', 'bad')
  })

  it('keeps the bar inside its track when over the maximum', () => {
    const { container } = render(<Meter label="m" value={250} max={100} />)
    expect(screen.getByRole('meter')).toHaveAttribute('aria-valuenow', '250')
    expect((container.querySelector('.ui-meter-fill') as HTMLElement).style.width).toBe('100%')
  })
})
