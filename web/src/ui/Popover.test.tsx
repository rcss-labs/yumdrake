import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { Popover } from './Popover'

function open() {
  render(
    <>
      <Popover title="Choices" trigger="Choose">
        <input aria-label="Search choices" />
        <button type="button">Pick one</button>
        <button type="button">Pick two</button>
      </Popover>
      <button type="button">After</button>
    </>,
  )
}

describe('the popover', () => {
  it('closes and returns to its button on Tab from the last control', async () => {
    open()
    await userEvent.click(screen.getByRole('button', { name: 'Choose' }))
    expect(screen.getByRole('dialog', { name: 'Choices' })).toBeInTheDocument()
    screen.getByRole('button', { name: 'Pick two' }).focus()
    await userEvent.tab()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Choose' })).toHaveFocus()
  })

  it('closes and returns to its button on Shift+Tab from the first control', async () => {
    open()
    await userEvent.click(screen.getByRole('button', { name: 'Choose' }))
    expect(screen.getByLabelText('Search choices')).toHaveFocus()
    await userEvent.tab({ shift: true })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Choose' })).toHaveFocus()
  })

  it('keeps Tab between the controls inside the menu', async () => {
    open()
    await userEvent.click(screen.getByRole('button', { name: 'Choose' }))
    await userEvent.tab()
    expect(screen.getByRole('button', { name: 'Pick one' })).toHaveFocus()
    expect(screen.getByRole('dialog', { name: 'Choices' })).toBeInTheDocument()
  })
})
