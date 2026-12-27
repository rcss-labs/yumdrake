import { useEffect, useState } from 'react'

const SEARCH_DELAY_MS = 300

/** The value, a little after it stopped changing. The first value is used at once. */
export function useDebounced(value: string): string {
  const [debounced, setDebounced] = useState(value)
  useEffect(() => {
    const timer = setTimeout(() => setDebounced(value), SEARCH_DELAY_MS)
    return () => clearTimeout(timer)
  }, [value])
  return debounced
}
