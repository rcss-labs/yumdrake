import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { assistantStatusFixture } from '../../test/fixtures'
import { AssistantContext, type AssistantApi, type AssistantOpenRequest } from './context'
import { AskButton } from './AskButton'
import { S } from './strings'

function assistantApi(visible: boolean, featuresOff: string[] = []): AssistantApi {
  return {
    status: featuresOff.length > 0 ? { ...assistantStatusFixture, features_off: featuresOff } : undefined,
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

  it('draws nothing when an admin turned off asking', () => {
    renderWith(assistantApi(true, ['ask']))
    expect(screen.queryByRole('button', { name: new RegExp(S.ask) })).toBeNull()
  })

  it('click opens the panel with task ask', () => {
    const api = assistantApi(true)
    renderWith(api)
    fireEvent.click(screen.getByRole('button', { name: new RegExp(S.ask) }))
    expect(api.open).toHaveBeenCalledWith({ task: 'ask', context: { page: 'other' } })
  })

  it('Ctrl+K no longer opens the assistant', () => {
    setPlatform('Win32')
    const api = assistantApi(true)
    renderWith(api)
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    expect(api.open).not.toHaveBeenCalled()
  })
})
