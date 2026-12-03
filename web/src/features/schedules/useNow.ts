import { useEffect, useState } from 'react'

/** The clock in milliseconds, read again every minute so "in 11h" does not go stale on a page left open. */
export function useNow(): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 60_000)
    return () => clearInterval(timer)
  }, [])
  return now
}
