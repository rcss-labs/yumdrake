import { useCallback, useState } from 'react'
import { isMacPlatform, useCommandK } from '../../shell/useCommandK'
import { Icon } from '../../ui'
import { CommandPalette } from './CommandPalette'
import { P } from './types'

/** The sidebar's Search button and the Cmd+K / Ctrl+K shortcut; both open the command palette. */
export function PaletteLauncher() {
  const [open, setOpen] = useState(false)
  const show = useCallback(() => setOpen(true), [])
  const hide = useCallback(() => setOpen(false), [])
  useCommandK(true, show)
  return (
    <>
      <button type="button" className="shell-palette" onClick={show}>
        <Icon name="search" />
        <span>{P.openButton}</span>
        <kbd aria-hidden="true">{isMacPlatform() ? '⌘K' : 'Ctrl+K'}</kbd>
      </button>
      <CommandPalette open={open} onClose={hide} />
    </>
  )
}
