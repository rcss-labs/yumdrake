import { useEffect } from 'react'

interface NavigatorWithClientHints {
  userAgentData?: { platform?: string }
}

export function isMacPlatform(): boolean {
  const hints = navigator as Navigator & NavigatorWithClientHints
  const platform = hints.userAgentData?.platform ?? navigator.platform
  return /mac|iphone|ipad|ipod/i.test(platform)
}

/** Calls onTrigger on Cmd+K (macOS) or Ctrl+K elsewhere, unless a modal dialog is open. Registers nothing when disabled. */
export function useAskShortcut(enabled: boolean, onTrigger: () => void): void {
  useEffect(() => {
    if (!enabled) return
    function onKeyDown(event: KeyboardEvent) {
      if (event.key.toLowerCase() !== 'k') return
      const usesMac = isMacPlatform()
      if (usesMac ? !event.metaKey : !event.ctrlKey) return
      if (document.querySelector('[aria-modal="true"]')) return
      event.preventDefault()
      onTrigger()
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [enabled, onTrigger])
}
