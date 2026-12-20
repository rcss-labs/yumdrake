import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { ChoiceCards } from './ChoiceCards'

const options = [
  { value: 'suggest', title: 'Suggest only', description: 'Never runs anything' },
  { value: 'confirm', title: 'Ask first', description: 'Runs after a click' },
]

describe('ChoiceCards', () => {
  it('marks the chosen card with aria-pressed inside a named group', () => {
    render(<ChoiceCards label="Action ceiling" options={options} value="confirm" onChange={() => {}} />)
    expect(screen.getByRole('group', { name: 'Action ceiling' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Ask first/ })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('button', { name: /Suggest only/ })).toHaveAttribute('aria-pressed', 'false')
  })

  it('shows the description and reports the picked value', async () => {
    const onChange = vi.fn()
    render(<ChoiceCards label="Action ceiling" options={options} value="confirm" onChange={onChange} />)
    expect(screen.getByText('Never runs anything')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Suggest only/ }))
    expect(onChange).toHaveBeenCalledWith('suggest')
  })
})
