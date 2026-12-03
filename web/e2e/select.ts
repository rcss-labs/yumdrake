import { expect, type Locator, type Page } from '@playwright/test'

// Every dropdown is a searchable combobox, so Playwright's selectOption (native <select> only) does not apply.
// These open the combobox, work on its list, and leave it closed.

/** Picks an option by its value (a string) or by its exact text ({ label }). */
export async function chooseOption(page: Page, combobox: Locator, choice: string | { label: string }) {
  await combobox.click()
  const option =
    typeof choice === 'string'
      ? page.locator(`[role="listbox"] [role="option"][data-value=${JSON.stringify(choice)}]`)
      : page.getByRole('listbox').getByRole('option', { name: choice.label, exact: true })
  await option.click()
  await expect(page.getByRole('listbox')).toHaveCount(0)
}

/** Asserts the texts of all the options, in order. */
export async function expectOptions(page: Page, combobox: Locator, texts: string[]) {
  await combobox.click()
  await expect(page.getByRole('listbox').getByRole('option')).toHaveText(texts)
  await page.keyboard.press('Escape')
  await expect(page.getByRole('listbox')).toHaveCount(0)
}

/** Asserts the value the combobox holds. */
export async function expectValue(combobox: Locator, value: string) {
  await expect(combobox).toHaveAttribute('data-value', value)
}
