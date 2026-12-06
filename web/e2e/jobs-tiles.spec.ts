import { expect, test } from '@playwright/test'
import { stubApprovals, stubFreezes } from './stubs'

// The Jobs page fits the window, so the tiles view must scroll inside its own box. jsdom has no layout,
// so this needs a real browser: many jobs on a short window, then the mouse wheel over the tiles.

const baseURL = process.env.YUMDRAKE_E2E_BASE_URL ?? ''
const email = process.env.YUMDRAKE_E2E_EMAIL ?? ''
const password = process.env.YUMDRAKE_E2E_PASSWORD ?? ''
const jobCount = 40

test('the tiles view scrolls on its own when the cards do not fit the window', async ({ page }) => {
  expect(baseURL, 'the global setup must provide the orchestrator address').not.toBe('')
  await stubApprovals(page)
  await stubFreezes(page)
  await page.setViewportSize({ width: 1280, height: 700 })

  // Sign in. The password is set natively so no step title shows it.
  await page.goto(`${baseURL}/sign-in`)
  await page.getByLabel('Email').fill(email)
  await page.getByLabel('Password').evaluate((element, secret) => {
    const input = element as HTMLInputElement
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set?.call(input, secret)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  }, password)
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).not.toHaveURL(/sign-in/)

  // Many copies of a real job, all in one folder, so the cards overflow the window.
  const real = (await (await page.request.get(`${baseURL}/api/v1/jobs`)).json()) as { jobs: Record<string, unknown>[] }
  const template = real.jobs[0]
  expect(template, 'a job of the fixture').toBeDefined()
  const jobs = Array.from({ length: jobCount }, (_, index) => ({
    ...template,
    id: 9000 + index,
    job_id: `scroll-job-${index}`,
    title: `Scroll job ${index}`,
    folder_id: 9000,
    folder: 'Scroll',
  }))
  await page.route('**/api/v1/jobs', (route) => route.fulfill({ json: { jobs } }))
  await page.route('**/api/v1/folders', (route) =>
    route.fulfill({ json: { folders: [{ id: 9000, name: 'Scroll', parent_id: null, path: ['Scroll'], job_count_total: jobCount }] } }),
  )

  await page.goto(`${baseURL}/jobs?view=tiles`)
  const first = page.getByRole('article', { name: 'Scroll job 0' })
  const last = page.getByRole('article', { name: `Scroll job ${jobCount - 1}` })
  await expect(first).toBeInViewport()
  await expect(last).not.toBeInViewport()

  await first.hover()
  for (let step = 0; step < 40; step++) {
    await page.mouse.wheel(0, 600)
    if (await last.isVisible() && (await last.evaluate((element) => element.getBoundingClientRect().bottom <= window.innerHeight))) break
  }
  await expect(last).toBeInViewport()
})
