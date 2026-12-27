import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { act } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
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

  it('closes on Shift+Tab from a checked radio that is not the first, because a radio group is one Tab stop', async () => {
    render(
      <Popover title="Order" trigger="Sort">
        <input type="radio" name="order" aria-label="First" onChange={() => {}} />
        <input type="radio" name="order" aria-label="Second" checked onChange={() => {}} />
        <input type="radio" name="order" aria-label="Third" onChange={() => {}} />
        <button type="button">Pick</button>
      </Popover>,
    )
    await userEvent.click(screen.getByRole('button', { name: 'Sort' }))
    screen.getByRole('radio', { name: 'Second' }).focus()
    await userEvent.tab({ shift: true })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Sort' })).toHaveFocus()
  })

  it('closes on Tab from the last Tab stop when the last control is an unchecked radio of a group', async () => {
    render(
      <Popover title="Order" trigger="Sort">
        <input type="radio" name="order" aria-label="First" checked onChange={() => {}} />
        <input type="radio" name="order" aria-label="Second" onChange={() => {}} />
      </Popover>,
    )
    await userEvent.click(screen.getByRole('button', { name: 'Sort' }))
    screen.getByRole('radio', { name: 'First' }).focus()
    await userEvent.tab()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  describe('when its size changes', () => {
    const original = window.ResizeObserver
    afterEach(() => {
      window.ResizeObserver = original
      vi.restoreAllMocks()
    })

    it('keeps the menu inside the window', async () => {
      let notify: () => void = () => {}
      window.ResizeObserver = class {
        constructor(callback: () => void) {
          notify = callback
        }
        observe() {}
        unobserve() {}
        disconnect() {}
      } as unknown as typeof ResizeObserver
      let menuHeight = 20
      vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
        const rect = this.getAttribute('role') === 'dialog' ? { top: 0, bottom: menuHeight, left: 0, right: 100, width: 100, height: menuHeight } : { top: 700, bottom: 720, left: 10, right: 60, width: 50, height: 20 }
        return { ...rect, x: rect.left, y: rect.top, toJSON: () => rect } as DOMRect
      })
      render(
        <Popover title="Choices" trigger="Choose">
          <button type="button">Pick</button>
        </Popover>,
      )
      await userEvent.click(screen.getByRole('button', { name: 'Choose' }))
      const menu = screen.getByRole('dialog', { name: 'Choices' })
      expect(menu.style.top).toBe('726px')
      // A longer list no longer fits under the button: the menu moves above it.
      menuHeight = 200
      act(() => notify())
      expect(menu.style.top).toBe('494px')
    })
  })
})
