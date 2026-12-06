import { expect, test } from '@playwright/test'
import { stubApprovals, stubFreezes, stubPlanRoutes } from './stubs'
import { chooseOption, expectValue } from './select'

const baseURL = process.env.YUMDRAKE_E2E_BASE_URL ?? ''
const email = process.env.YUMDRAKE_E2E_EMAIL ?? ''
const password = process.env.YUMDRAKE_E2E_PASSWORD ?? ''

const jobTitle = 'Backend and microservices'
const scheduleName = 'Weekday evening deploy'

test('a person creates a weekly schedule, sees it listed, pauses it and deletes it', async ({ page }) => {
  expect(baseURL, 'the global setup must provide the orchestrator address').not.toBe('')
  await stubApprovals(page)
  await stubFreezes(page)
  // The versions the form reads come from the registry; the test arranges them as the Run tab test does.
  await stubPlanRoutes(page)

  await page.goto(`${baseURL}/schedules`)
  await expect(page).toHaveURL(/\/sign-in/)
  await page.getByLabel('Email').fill(email)
  // The value is set natively so Playwright does not write the password into a step title.
  await page.getByLabel('Password').evaluate((element, secret) => {
    const input = element as HTMLInputElement
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set?.call(input, secret)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  }, password)
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page.getByRole('heading', { name: 'Schedules', level: 1 })).toBeVisible()

  // Open Schedules from the sidebar, which sits between Approvals and Freezes.
  const nav = page.getByRole('navigation', { name: 'Main' })
  await nav.getByRole('link', { name: 'Jobs' }).click()
  await nav.getByRole('link', { name: 'Schedules' }).click()
  await expect(page).toHaveURL(/\/schedules$/)
  await expect(page.getByText('Nothing is scheduled yet.')).toBeVisible()

  // Create a weekly schedule: Monday and Friday at 20:00.
  await page.getByRole('link', { name: 'New schedule' }).click()
  await expect(page.getByRole('heading', { name: 'New schedule', level: 1 })).toBeVisible()
  await page.getByLabel('Name', { exact: true }).fill(scheduleName)
  await chooseOption(page, page.getByLabel('Job', { exact: true }), { label: jobTitle })
  await expectValue(page.getByLabel('Environment', { exact: true }), 'hetzner-01')
  // No version is chosen for the person: a schedule needs one picked.
  await chooseOption(page, page.getByLabel('Backend services version'), '1.0.0')
  await page.getByRole('button', { name: 'Every week' }).click()
  // A new schedule starts with the work week picked; start from none.
  await page.getByRole('button', { name: 'Clear' }).click()
  await page.getByRole('button', { name: 'Monday' }).click()
  await page.getByRole('button', { name: 'Friday' }).click()
  await page.getByLabel('Time', { exact: true }).fill('20:00')
  await page.getByRole('button', { name: 'Create schedule' }).click()

  // The schedule's own page, then the list.
  await expect(page.getByRole('heading', { name: scheduleName, level: 1 })).toBeVisible()
  await expect(page.getByText("Hasn't come due yet.", { exact: false })).toBeVisible()
  await nav.getByRole('link', { name: 'Schedules' }).click()
  const table = page.getByRole('table', { name: 'Schedules' })
  const row = table.getByRole('row', { name: new RegExp(scheduleName) })
  await expect(row).toBeVisible()
  await expect(row).toContainText('hetzner-01')

  // Pause it with the switch on its row, then delete it from its own page after the confirmation.
  await row.getByRole('switch', { name: `Pause ${scheduleName}` }).click()
  await expect(row.getByRole('switch', { name: `Resume ${scheduleName}` })).toHaveAttribute('aria-checked', 'false')
  await row.getByRole('link', { name: scheduleName }).click()
  await expect(page.getByRole('heading', { name: new RegExp(scheduleName), level: 1 })).toBeVisible()
  await page.getByRole('button', { name: 'Delete', exact: true }).click()
  await page.getByRole('button', { name: 'Delete schedule' }).click()
  await expect(page).toHaveURL(/\/schedules$/)
  await expect(page.getByText('Nothing is scheduled yet.')).toBeVisible()
})
