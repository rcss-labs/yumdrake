import { expect, test } from '@playwright/test'
import { stubApprovals, stubFreezes } from './stubs'

// The command palette in a real browser: Control+K (CI runs on Linux), the keyboard only, then a job and its Run tab.
// jsdom has no focus restoration or real key events for a native dialog, so this runs against the real orchestrator.

const baseURL = process.env.YUMDRAKE_E2E_BASE_URL ?? ''
const email = process.env.YUMDRAKE_E2E_EMAIL ?? ''
const password = process.env.YUMDRAKE_E2E_PASSWORD ?? ''
const jobTitle = 'Backend and microservices'

// Strings of web/src/features/palette/types.ts (P); e2e cannot import from src, so they are repeated here.
const dialogLabel = 'Command palette'
const inputLabel = 'Search pages, jobs, services, runs and actions'
const listLabel = 'Results'
const recentTag = 'Recent'

test('the command palette opens from the keyboard, filters, opens a job, remembers it and starts its Run tab', async ({ page }) => {
  test.setTimeout(120_000)
  expect(baseURL, 'the global setup must provide the orchestrator address').not.toBe('')
  await stubApprovals(page)
  await stubFreezes(page)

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
  await page.goto(`${baseURL}/jobs`)
  await expect(page.getByRole('heading', { name: 'Jobs', level: 1 })).toBeVisible()

  // The fixture job, as the server lists it; its id is the path the palette opens.
  const listed = (await (await page.request.get(`${baseURL}/api/v1/jobs`)).json()) as { jobs: { job_id: string; title: string }[] }
  const job = listed.jobs.find((candidate) => candidate.title === jobTitle)
  expect(job, `the fixture has a job titled "${jobTitle}"`).toBeDefined()
  const jobPath = `/jobs/${job?.job_id}`

  const dialog = page.getByRole('dialog', { name: dialogLabel })
  const input = page.getByRole('combobox', { name: inputLabel })
  const list = page.getByRole('listbox', { name: listLabel })

  // Open with the shortcut: the dialog shows, the search box has the focus, and the list has at least two entries.
  await page.keyboard.press('Control+K')
  await expect(dialog).toBeVisible()
  await expect(input).toBeFocused()
  await expect(list.getByRole('option').nth(1)).toBeVisible()

  // Up and Down move the active entry; Up again brings it back to the first.
  const firstActive = await input.getAttribute('aria-activedescendant')
  await page.keyboard.press('ArrowDown')
  await expect(input).not.toHaveAttribute('aria-activedescendant', firstActive ?? '')
  await page.keyboard.press('ArrowUp')
  await expect(input).toHaveAttribute('aria-activedescendant', firstActive ?? '')

  // Typing filters the list down to the job; Enter opens it.
  await input.pressSequentially(jobTitle)
  await expect(list.getByRole('option').first()).toContainText(jobTitle)
  await page.keyboard.press('Enter')
  await expect(page).toHaveURL((url) => url.pathname === jobPath)
  await expect(dialog).toBeHidden()

  // Reopened, the job is the first entry and carries the Recent tag.
  await page.keyboard.press('Control+K')
  await expect(dialog).toBeVisible()
  await expect(list.getByRole('option').first()).toContainText(recentTag)
  await expect(list.getByRole('option').first()).toContainText(jobTitle)

  // Escape closes it, and the focus is not left inside the closed dialog.
  await page.keyboard.press('Escape')
  await expect(dialog).toBeHidden()
  await expect.poll(() => page.evaluate(() => document.activeElement?.closest('dialog') ?? null)).toBeNull()

  // The Run action for the job opens its Run tab.
  await page.keyboard.press('Control+K')
  await input.pressSequentially(`Run ${jobTitle}`)
  await expect(list.getByRole('option').first()).toContainText(`Run ${jobTitle}`)
  await page.keyboard.press('Enter')
  await expect(page).toHaveURL((url) => url.pathname === jobPath && url.searchParams.get('tab') === 'run')
  await expect(page.getByRole('tab', { name: 'Run' })).toHaveAttribute('aria-selected', 'true')
})
