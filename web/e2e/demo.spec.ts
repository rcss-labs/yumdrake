import { expect, test } from '@playwright/test'

// The demo in a real browser (scripts/demo-check.sh runs this against the demo it started, through
// playwright.demo.config.ts): the deployer signs in with the demo's public sign-in, picks a version in the version
// picker, runs it (it starts at once), sees what the plan changes and watches it succeed. The runner behind it runs the real
// steps against the demo's local AWS. qa is used because the script's API and CLI checks work in dev.

const baseURL = process.env.YUMDRAKE_DEMO_URL ?? ''
const email = 'deployer@demo.yumdrake.test'
const password = 'demo-deployer-password' // public: it is printed in the README

test('the deployer picks a version, runs it, reads the plan and it succeeds', async ({ page }) => {
  expect(baseURL, 'YUMDRAKE_DEMO_URL must be the address of the running demo').not.toBe('')
  const problems: string[] = []
  page.on('pageerror', (error) => problems.push(`page error: ${error.message}`))

  await page.goto(`${baseURL}/sign-in`)
  await page.getByLabel('Email').fill(email)
  await page.getByLabel('Password').fill(password)
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).not.toHaveURL(/sign-in/)

  await page.goto(`${baseURL}/jobs`)
  await page.getByRole('table', { name: 'Jobs' }).getByRole('link', { name: 'Deploy the web frontend' }).click()
  await page.getByRole('tab', { name: 'Run' }).click()
  await expect(page.getByRole('heading', { name: 'Environment', level: 2 })).toBeVisible()
  await page.getByLabel('Environment', { exact: true }).selectOption({ label: 'qa (preprod)' })

  // The version picker offers the versions the local AWS really holds, the newest first.
  const picker = page.getByLabel('Web frontend version')
  await expect(picker.locator('option')).toHaveText(['1.4.2 (newest)', '1.4.1'])
  await picker.selectOption('1.4.2')
  await expect(page.getByText('Web frontend: 1 service at 1.4.2')).toBeVisible()
  await page.getByRole('button', { name: 'Run', exact: true }).click()

  // The run starts at once; its plan shows the change: the version, and which keys of the env file change.
  await expect(page).toHaveURL(/\/runs\/\d+$/)
  const plan = page.locator('.plan-panel')
  await expect(plan).toContainText('1.4.1')
  await expect(plan).toContainText('1.4.2')
  await expect(plan).toContainText('web.env')
  await expect(plan.getByText('NEW_FLAG')).toBeVisible()

  await expect(page.getByRole('heading', { name: /^Run #\d+/ }).getByText('Succeeded', { exact: true })).toBeVisible({ timeout: 240_000 })
  expect(problems, 'the browser reported errors').toEqual([])
})

test('the viewer opens the how-to guide and jumps to a step from the on-page navigation', async ({ page }) => {
  expect(baseURL, 'YUMDRAKE_DEMO_URL must be the address of the running demo').not.toBe('')
  const problems: string[] = []
  page.on('pageerror', (error) => problems.push(`page error: ${error.message}`))

  await page.goto(`${baseURL}/sign-in`)
  await page.getByLabel('Email').fill('viewer@demo.yumdrake.test')
  await page.getByLabel('Password').fill('demo-viewer-password') // public: it is printed in the README
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).not.toHaveURL(/sign-in/)

  await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'How-To use Yumdrake' }).click()
  await expect(page.getByRole('heading', { name: 'How-To use Yumdrake', level: 1 })).toBeVisible()

  const step = page.getByRole('heading', { name: 'Step 3: a job file' })
  await expect(step).not.toBeInViewport()
  await page.getByRole('navigation', { name: 'On this page' }).getByRole('link', { name: 'Step 3: a job file' }).click()
  await expect(step).toBeInViewport()
  expect(problems, 'the browser reported errors').toEqual([])
})
