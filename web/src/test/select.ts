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

// The options of a Select as [value, text], read by opening it and closing it again.
export async function optionsOf(user: User, combobox: HTMLElement) {
  await user.click(combobox)
  const listbox = await screen.findByRole('listbox')
  const options = within(listbox)
    .getAllByRole('option')
    .map((option) => [option.getAttribute('data-value') ?? '', option.textContent?.trim() ?? ''] as const)
  await user.keyboard('{Escape}')
  return options
}
