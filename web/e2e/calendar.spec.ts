import { expect, test } from '@playwright/test'
import { stubApprovals } from './stubs'

const baseURL = process.env.YUMDRAKE_E2E_BASE_URL ?? ''
const email = process.env.YUMDRAKE_E2E_EMAIL ?? ''
const password = process.env.YUMDRAKE_E2E_PASSWORD ?? ''

const freezeReason = 'Calendar e2e freeze'
const bandName = `Freeze: ${freezeReason}, hetzner-01`

test('a person sees a freeze on the calendar, switches to the week view and opens it', async ({ page }) => {
  expect(baseURL, 'the global setup must provide the orchestrator address').not.toBe('')
  // Freezes are not stubbed: the band comes from the real orchestrator.
  await stubApprovals(page)

  await page.goto(`${baseURL}/calendar`)
  await expect(page).toHaveURL(/\/sign-in/)
  await page.getByLabel('Email').fill(email)
  // The value is set natively so Playwright does not write the password into a step title.
  await page.getByLabel('Password').evaluate((element, secret) => {
    const input = element as HTMLInputElement
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set?.call(input, secret)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  }, password)
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).not.toHaveURL(/sign-in/)

  await page.goto(`${baseURL}/`)
  const nav = page.getByRole('navigation', { name: 'Main' })
  await nav.getByRole('link', { name: 'Calendar' }).click()
  await expect(page).toHaveURL(/\/calendar/)
  await expect(page.getByRole('heading', { name: 'Calendar', level: 1 })).toBeVisible()

  // A freeze on hetzner-01 that lasts four hours: the calendar draws it as a band over the current week.
  const expiresAt = new Date(Date.now() + 4 * 60 * 60 * 1000).toISOString()
  const created = await page.request.post(`${baseURL}/api/v1/admin/freezes`, {
    headers: { Origin: baseURL },
    data: { environment: 'hetzner-01', jobs: [], reason: freezeReason, expires_at: expiresAt },
  })
  expect(created.status(), 'creating the freeze').toBe(201)
  const freezeId = ((await created.json()) as { id: number }).id

  try {
    await page.reload()
    // Started on a Sunday evening, the freeze crosses Monday: the month view draws two bands with this name.
    const band = page.getByRole('link', { name: bandName })
    await expect(band.first()).toBeVisible()

    await page.getByRole('group', { name: 'View' }).getByRole('button', { name: 'Week' }).click()
    await expect(band.first()).toBeVisible()

    const bar = page.getByRole('group', { name: 'Filter and sort' })
    await bar.getByRole('button', { name: 'Environment' }).click()
    // The choice goes through the address, so the box is ticked a moment after the click: check() does not wait for that.
    const choice = page.getByRole('dialog', { name: 'Environment' }).getByRole('checkbox', { name: 'prod-01', exact: true })
    await choice.click()
    await expect(choice).toBeChecked()
    await page.keyboard.press('Escape')
    await expect(band).toHaveCount(0)
    await bar.getByRole('button', { name: 'Remove the filter Environment' }).click()
    await expect(band.first()).toBeVisible()

    await band.first().click()
    await expect(page).toHaveURL(/\/freezes$/)
  } finally {
    // Lift the freeze whatever happened, so later files see no active freeze.
    const lifted = await page.request.delete(`${baseURL}/api/v1/admin/freezes/${freezeId}`, { headers: { Origin: baseURL } })
    expect(lifted.status(), 'lifting the freeze').toBeLessThan(300)
  }
})
