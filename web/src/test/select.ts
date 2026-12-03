import { screen, within } from '@testing-library/react'
import type userEvent from '@testing-library/user-event'

type User = ReturnType<typeof userEvent.setup> | typeof userEvent

// The searchable Select shows its options only while open. This opens it, picks the option whose text or value
// equals `choice` (what userEvent.selectOptions used to accept on a native select), and leaves it closed.
export async function chooseOption(user: User, combobox: HTMLElement, choice: string) {
  await user.click(combobox)
  const listbox = await screen.findByRole('listbox')
  const match = within(listbox)
    .getAllByRole('option')
    .find((option) => option.textContent?.trim() === choice || option.getAttribute('data-value') === choice)
  if (!match) throw new Error(`No option with text or value "${choice}" in the open list`)
  await user.click(match)
}

// The value the Select currently holds (the native `toHaveValue` check for a select).
export function selectedValue(combobox: HTMLElement) {
  return combobox.getAttribute('data-value')
}

// Opens a Select, reads what is in its list, and closes it again.
async function readList<T>(user: User, combobox: HTMLElement, read: (listbox: HTMLElement) => T) {
  await user.click(combobox)
  const result = read(await screen.findByRole('listbox'))
  await user.keyboard('{Escape}')
  return result
}

// The text of every option, in order.
export function optionLabels(user: User, combobox: HTMLElement) {
  return readList(user, combobox, (listbox) =>
    within(listbox)
      .getAllByRole('option')
      .map((option) => option.textContent),
  )
}

// The option with this accessible name (a string or pattern), with its disabled state and text.
export function optionNamed(user: User, combobox: HTMLElement, name: string | RegExp) {
  return readList(user, combobox, (listbox) => {
    const option = within(listbox).getByRole('option', { name })
    return { disabled: option.getAttribute('aria-disabled') === 'true', text: option.textContent }
  })
}

// The headings of the option groups, in order.
export function groupHeadings(user: User, combobox: HTMLElement) {
  return readList(user, combobox, (listbox) =>
    within(listbox)
      .getAllByRole('group')
      .map((group) => group.getAttribute('aria-labelledby'))
      .map((id) => document.getElementById(id ?? '')?.textContent),
  )
}
