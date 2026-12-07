import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { Select } from './Select'

function optionNamed(name: string) {
  return within(screen.getByRole('listbox')).getByRole('option', { name })
}

describe('Select option attributes', () => {
  it('gives each option its className and title, and keeps it selectable', async () => {
    const onChange = vi.fn()
    render(
      <Select aria-label="Version" value="1.0.0" onChange={onChange}>
        <option value="1.0.0">1.0.0</option>
        <option value="1.1.0" className="run-option-refused" title="Not allowed: staging has not run it">
          1.1.0
        </option>
      </Select>,
    )
    await userEvent.click(screen.getByRole('combobox', { name: 'Version' }))

    const refused = optionNamed('1.1.0')
    expect(refused).toHaveClass('run-option-refused')
    expect(refused).toHaveClass('ui-select-option')
    expect(refused).toHaveAttribute('title', 'Not allowed: staging has not run it')
    expect(refused).not.toHaveAttribute('aria-disabled')

    await userEvent.click(refused)
    expect(onChange).toHaveBeenCalledTimes(1)
    expect(onChange.mock.calls[0]![0].target.value).toBe('1.1.0')
  })

  it('renders an option without className or title as before', async () => {
    render(
      <Select aria-label="Version" value="1.0.0" onChange={() => {}}>
        <option value="1.0.0">1.0.0</option>
      </Select>,
    )
    await userEvent.click(screen.getByRole('combobox', { name: 'Version' }))
    const plain = optionNamed('1.0.0')
    expect(plain.className).toBe('ui-select-option ui-select-option-active')
    expect(plain).not.toHaveAttribute('title')
  })
})
