import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { AssistantContext, type AssistantApi, type AssistantOpenRequest } from './context'
import { AskButton } from './AskButton'
import { ConfirmDialog } from '../../ui/Dialog'
import { S } from './strings'

function assistantApi(visible: boolean): AssistantApi {
  return {
    status: undefined,
    visible,
    open: vi.fn<(request: AssistantOpenRequest) => void>(),
    setPage: vi.fn(),
    focus: null,
    setFocus: vi.fn(),
  }
}

function renderWith(api: AssistantApi) {
  return render(
    <AssistantContext.Provider value={api}>
      <AskButton />
    </AssistantContext.Provider>,
  )
}

function setPlatform(platform: string) {
  vi.spyOn(navigator, 'platform', 'get').mockReturnValue(platform)
}

afterEach(() => {
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

describe('the Ask Yumdrake button', () => {
  it('draws nothing when the assistant is not visible', () => {
    const api = assistantApi(false)
    renderWith(api)
    expect(screen.queryByRole('button', { name: new RegExp(S.ask) })).toBeNull()
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    expect(api.open).not.toHaveBeenCalled()
  })

  it('click opens the panel with task ask', () => {
    const api = assistantApi(true)
    renderWith(api)
    fireEvent.click(screen.getByRole('button', { name: new RegExp(S.ask) }))
    expect(api.open).toHaveBeenCalledWith({ task: 'ask', context: { page: 'other' } })
  })

  it('Ctrl+K opens it off macOS', () => {
    setPlatform('Win32')
    const api = assistantApi(true)
    renderWith(api)
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    expect(api.open).toHaveBeenCalledWith({ task: 'ask', context: { page: 'other' } })
  })

  it('Cmd+K opens it on macOS', () => {
    setPlatform('MacIntel')
    const api = assistantApi(true)
    renderWith(api)
    fireEvent.keyDown(window, { key: 'k', metaKey: true })
    expect(api.open).toHaveBeenCalledWith({ task: 'ask', context: { page: 'other' } })
  })

  it('the shortcut is ignored under a modal dialog', () => {
    const api = assistantApi(true)
    renderWith(api)
    const dialog = document.createElement('div')
    dialog.setAttribute('aria-modal', 'true')
    document.body.appendChild(dialog)
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    expect(api.open).not.toHaveBeenCalled()
  })

  it('the shortcut is ignored while a real ConfirmDialog is open, and works again once it closes', () => {
    const api = assistantApi(true)
    const dialog = (open: boolean) => (
      <AssistantContext.Provider value={api}>
        <AskButton />
        <ConfirmDialog open={open} title="Sure?" body="This does a thing." confirmLabel="Do it" onConfirm={() => {}} onCancel={() => {}} />
      </AssistantContext.Provider>
    )
    const { rerender } = render(dialog(true))
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    expect(api.open).not.toHaveBeenCalled()
    rerender(dialog(false))
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    expect(api.open).toHaveBeenCalledTimes(1)
  })
})
