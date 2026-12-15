import { screen } from '@testing-library/react'

/** The StatTile with this label. (The label text also heads table columns, so a plain text query is ambiguous.) */
export function tile(label: string): HTMLElement {
  const found = Array.from(document.querySelectorAll<HTMLElement>('.ui-tile')).find(
    (element) => element.querySelector('.ui-tile-label')?.textContent === label,
  )
  if (!found) {
    screen.debug(undefined, 0)
    throw new Error(`No tile labelled "${label}"`)
  }
  return found
}
