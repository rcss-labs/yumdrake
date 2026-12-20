import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { Switch } from './Switch'

describe('Switch', () => {
  it('is a switch with its state and name', () => {
    render(<Switch label="Enabled" checked onChange={() => {}} />)
    expect(screen.getByRole('switch', { name: 'Enabled' })).toHaveAttribute('aria-checked', 'true')
  })

  it('toggles on click', async () => {
    const onChange = vi.fn()
    render(<Switch label="Enabled" checked={false} onChange={onChange} />)
    await userEvent.click(screen.getByRole('switch'))
    expect(onChange).toHaveBeenCalledWith(true)
  })

  it('toggles with Space', async () => {
    const onChange = vi.fn()
    render(<Switch label="Enabled" checked onChange={onChange} />)
    screen.getByRole('switch').focus()
    await userEvent.keyboard(' ')
    expect(onChange).toHaveBeenCalledWith(false)
  })

  it('does nothing when disabled', async () => {
    const onChange = vi.fn()
    render(<Switch label="Enabled" checked disabled onChange={onChange} />)
    await userEvent.click(screen.getByRole('switch'))
    expect(onChange).not.toHaveBeenCalled()
  })
})
