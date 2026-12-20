import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { Gauge } from './Gauge'

describe('Gauge', () => {
  it('names the spent and projected percentages', () => {
    render(<Gauge label="Month budget" spent={54} projected={84} max={100} />)
    expect(screen.getByRole('img', { name: 'Month budget: 54% spent, 84% projected' })).toBeInTheDocument()
  })

  it('clamps values over the maximum to 100%', () => {
    render(<Gauge label="Budget" spent={150} projected={300} max={100} />)
    expect(screen.getByRole('img', { name: 'Budget: 100% spent, 100% projected' })).toBeInTheDocument()
  })

  it('does not crash on a zero maximum', () => {
    render(<Gauge label="Budget" spent={5} projected={5} max={0} />)
    expect(screen.getByRole('img', { name: 'Budget: 0% spent, 0% projected' })).toBeInTheDocument()
  })

  it('renders its children in the centre', () => {
    render(<Gauge label="Budget" spent={1} projected={2} max={10}><b>$1</b></Gauge>)
    expect(screen.getByText('$1')).toBeInTheDocument()
  })
})
