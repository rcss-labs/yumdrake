import { fireEvent, render } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ConfirmDialog } from '../ui/Dialog'
import { useCommandK } from './useCommandK'

function Harness({ enabled, onTrigger }: { enabled: boolean; onTrigger: () => void }) {
  useCommandK(enabled, onTrigger)
  return null
}

function setPlatform(platform: string) {
  vi.spyOn(navigator, 'platform', 'get').mockReturnValue(platform)
}

afterEach(() => {
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

describe('useCommandK', () => {
  it('Ctrl+K triggers off macOS', () => {
    setPlatform('Win32')
    const onTrigger = vi.fn()
    render(<Harness enabled onTrigger={onTrigger} />)
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    expect(onTrigger).toHaveBeenCalledTimes(1)
  })

  it('Cmd+K triggers on macOS', () => {
    setPlatform('MacIntel')
    const onTrigger = vi.fn()
    render(<Harness enabled onTrigger={onTrigger} />)
    fireEvent.keyDown(window, { key: 'k', metaKey: true })
    expect(onTrigger).toHaveBeenCalledTimes(1)
  })

  it('Ctrl+K does nothing on macOS', () => {
    setPlatform('MacIntel')
    const onTrigger = vi.fn()
    render(<Harness enabled onTrigger={onTrigger} />)
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    expect(onTrigger).not.toHaveBeenCalled()
  })

  it('nothing is registered when disabled', () => {
    setPlatform('Win32')
    const onTrigger = vi.fn()
    render(<Harness enabled={false} onTrigger={onTrigger} />)
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    expect(onTrigger).not.toHaveBeenCalled()
  })

  it('is ignored under an aria-modal element', () => {
    setPlatform('Win32')
    const onTrigger = vi.fn()
    render(<Harness enabled onTrigger={onTrigger} />)
    const dialog = document.createElement('div')
    dialog.setAttribute('aria-modal', 'true')
    document.body.appendChild(dialog)
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    expect(onTrigger).not.toHaveBeenCalled()
  })

  it("the shortcut's browser default is prevented even under a modal", () => {
    setPlatform('Win32')
    const onTrigger = vi.fn()
    render(<Harness enabled onTrigger={onTrigger} />)
    const dialog = document.createElement('div')
    dialog.setAttribute('aria-modal', 'true')
    document.body.appendChild(dialog)
    const notCancelled = fireEvent.keyDown(window, { key: 'k', ctrlKey: true, cancelable: true })
    expect(notCancelled).toBe(false)
    expect(onTrigger).not.toHaveBeenCalled()
  })

  it('is ignored while a real ConfirmDialog is open, and works again once it closes', () => {
    setPlatform('Win32')
    const onTrigger = vi.fn()
    const dialog = (open: boolean) => (
      <>
        <Harness enabled onTrigger={onTrigger} />
        <ConfirmDialog open={open} title="Sure?" body="This does a thing." confirmLabel="Do it" onConfirm={() => {}} onCancel={() => {}} />
      </>
    )
    const { rerender } = render(dialog(true))
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    expect(onTrigger).not.toHaveBeenCalled()
    rerender(dialog(false))
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    expect(onTrigger).toHaveBeenCalledTimes(1)
  })
})
