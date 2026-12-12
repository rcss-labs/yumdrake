import { useEffect } from 'react'

interface NavigatorWithClientHints {
  userAgentData?: { platform?: string }
}

export function isMacPlatform(): boolean {
  const hints = navigator as Navigator & NavigatorWithClientHints
  const platform = hints.userAgentData?.platform ?? navigator.platform
  return /mac|iphone|ipad|ipod/i.test(platform)
}

/**
 * True while a modal is open: an element marked aria-modal, or a native dialog. The app opens every dialog with
 * showModal; `dialog[open]` is checked instead of `dialog:modal` because jsdom does not know :modal.
 */
function modalOpen(): boolean {
  return document.querySelector('[aria-modal="true"], dialog[open]') !== null
}

/** Calls onTrigger on Cmd+K (macOS) or Ctrl+K elsewhere, unless a modal dialog is open. Registers nothing when disabled. */
export function useCommandK(enabled: boolean, onTrigger: () => void): void {
  useEffect(() => {
    if (!enabled) return
    function onKeyDown(event: KeyboardEvent) {
      if (event.key.toLowerCase() !== 'k') return
      const usesMac = isMacPlatform()
      if (usesMac ? !event.metaKey : !event.ctrlKey) return
      // The browser's own Ctrl+K (search bar) is suppressed even when the palette does not open.
      event.preventDefault()
      if (modalOpen()) return
      onTrigger()
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [enabled, onTrigger])
}
