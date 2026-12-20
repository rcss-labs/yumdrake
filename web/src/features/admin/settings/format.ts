export const usd = (value: number) => `$${value.toFixed(2)}`

export const count = (value: number) => value.toLocaleString('en-US')

/** An ISO time from the server, or null when it is absent or Go's zero time. */
export function knownTime(iso: string | null | undefined): string | null {
  if (!iso || iso.startsWith('0001-')) return null
  return iso
}
