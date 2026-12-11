/** Number and date styles shared by the assistant screens, so one amount reads the same on every tab. */

/** Whole number with thousands separators: "11,900". */
export const count = (value: number) => Math.round(value).toLocaleString('en-US')

/** Dollars with thousands separators and two decimals: "$1,234.50". */
export const money = (value: number) => `$${value.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`

/** Dollars with three decimals, for amounts that are often a fraction of a cent: "$0.033". */
export const moneyFine = (value: number) => `$${value.toLocaleString('en-US', { minimumFractionDigits: 3, maximumFractionDigits: 3 })}`

/** "9 Dec" and "9 December 2026" from "2026-12-09", read as that calendar day in any time zone. */
export function dayLabels(date: string): { label: string; title: string } {
  const parsed = new Date(`${date}T00:00:00Z`)
  if (Number.isNaN(parsed.getTime())) return { label: date, title: date }
  const format = (options: Intl.DateTimeFormatOptions) => parsed.toLocaleDateString('en-GB', { ...options, timeZone: 'UTC' })
  return { label: format({ day: 'numeric', month: 'short' }), title: format({ day: 'numeric', month: 'long', year: 'numeric' }) }
}
