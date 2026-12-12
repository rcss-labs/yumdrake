import { fireEvent, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderApp } from '../../test/render'
import { adminMe } from '../../test/fixtures'
import { PaletteLauncher } from './PaletteLauncher'
import { P } from './types'

vi.mock('./usePaletteItems', () => ({ usePaletteItems: () => [] }))

function setPlatform(platform: string) {
  vi.spyOn(navigator, 'platform', 'get').mockReturnValue(platform)
}

async function renderLauncher() {
  renderApp(<PaletteLauncher />, { me: adminMe })
  await screen.findByRole('button', { name: new RegExp(P.openButton) })
}

afterEach(() => {
  vi.restoreAllMocks()
  document.body.querySelectorAll('[aria-modal]').forEach((element) => element.remove())
})

describe('the palette launcher', () => {
  it('Ctrl+K opens it off macOS', async () => {
    setPlatform('Win32')
    await renderLauncher()
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    expect(await screen.findByRole('dialog', { name: P.dialogLabel })).toBeInTheDocument()
  })

  it('Cmd+K opens it on macOS', async () => {
    setPlatform('MacIntel')
    await renderLauncher()
    fireEvent.keyDown(window, { key: 'k', metaKey: true })
    expect(await screen.findByRole('dialog', { name: P.dialogLabel })).toBeInTheDocument()
  })

  it('the shortcut is ignored under another modal dialog', async () => {
    setPlatform('Win32')
    await renderLauncher()
    const modal = document.createElement('div')
    modal.setAttribute('aria-modal', 'true')
    document.body.appendChild(modal)
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    expect(screen.queryByRole('dialog', { name: P.dialogLabel })).toBeNull()
  })

  it('the Search button opens it', async () => {
    await renderLauncher()
    await userEvent.click(screen.getByRole('button', { name: new RegExp(P.openButton) }))
    expect(await screen.findByRole('dialog', { name: P.dialogLabel })).toBeInTheDocument()
  })
})
