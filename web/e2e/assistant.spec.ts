import { expect, test, type Browser, type Locator, type Page } from '@playwright/test'

// The assistant in a real browser: the real orchestrator, the real assistant service and its fake provider, which
// answers from e2e/assistant-scripts.json. The stack is the third one global-setup starts (YUMDRAKE_WEBSTACK_ASSISTANT=1);
// it holds a failed dev run, a prod run waiting for approval, and four people who all share the one password.

const baseURL = process.env.YUMDRAKE_E2E_ASSISTANT_BASE_URL ?? ''
const password = process.env.YUMDRAKE_E2E_ASSISTANT_PASSWORD ?? ''
const sharedKey = process.env.YUMDRAKE_E2E_ASSISTANT_KEY ?? ''
const failedRun = Number(process.env.YUMDRAKE_E2E_ASSISTANT_FAILED_RUN ?? '0')
const approvalRun = Number(process.env.YUMDRAKE_E2E_ASSISTANT_APPROVAL_RUN ?? '0')
const people = {
  admin: process.env.YUMDRAKE_E2E_ASSISTANT_ADMIN_EMAIL ?? '',
  asker: process.env.YUMDRAKE_E2E_ASSISTANT_ASKER_EMAIL ?? '',
  budget: process.env.YUMDRAKE_E2E_ASSISTANT_BUDGET_EMAIL ?? '',
  reader: process.env.YUMDRAKE_E2E_ASSISTANT_READER_EMAIL ?? '',
}
const defaultAnswer = 'This is the scripted answer of the test provider.'

test.describe.configure({ mode: 'serial' })

/** Watches one page for browser problems and for the assistant's shared key in anything the browser sees. */
class Watch {
  private problems: string[] = []
  private bodies: Promise<string>[] = []
  private seen: string[] = []

  constructor(page: Page) {
    page.on('console', (message) => {
      this.seen.push(message.text())
      if (message.type() === 'error' && !message.text().includes('status of 401') && !message.text().includes('status of 429') && !message.text().includes('status of 404')) {
        this.problems.push(`console error: ${message.text()}`)
      }
    })
    page.on('pageerror', (error) => this.problems.push(`page error: ${error.message}`))
    page.on('response', (response) => {
      const path = new URL(response.url()).pathname
      const refused = response.status() === 401 && path === '/api/v1/me'
      // A run that is still resolving has no plan yet: the run page asks and gets 404 until it does.
      const noPlanYet = response.status() === 404 && /^\/api\/v1\/runs\/\d+\/plan$/.test(path)
      if (response.status() >= 400 && !refused && !noPlanYet && response.status() !== 429) this.problems.push(`${response.status()} from ${path}`)
      if (!path.startsWith('/api/') || (response.headers()['content-type'] ?? '').includes('text/event-stream')) return
      this.bodies.push(response.text().catch(() => ''))
    })
  }

  /** Fails if the browser reported an error or saw the shared key in the page, the console or a response body. */
  async assertClean(page: Page) {
    expect(sharedKey, 'the global setup must provide the assistant key').not.toBe('')
    const seen = [await page.locator('body').innerText(), ...this.seen, ...(await Promise.all(this.bodies))]
    expect(seen.some((text) => text.includes(sharedKey)), 'the assistant key reached the browser').toBe(false)
    expect(this.problems, 'the browser reported errors').toEqual([])
  }
}

async function signIn(page: Page, email: string) {
  expect(baseURL, 'the global setup must provide the assistant stack').not.toBe('')
  await page.goto(`${baseURL}/sign-in`)
  await page.getByLabel('Email').fill(email)
  // The password is set natively so no step title shows it.
  await page.getByLabel('Password').evaluate((element, secret) => {
    const input = element as HTMLInputElement
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set?.call(input, secret)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  }, password)
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).not.toHaveURL(/sign-in/)
}

async function signedIn(page: Page, email: string): Promise<Watch> {
  const watch = new Watch(page)
  await signIn(page, email)
  return watch
}

const panelOf = (page: Page): Locator => page.getByRole('complementary', { name: 'Assistant' })

/**
 * Cmd+K / Ctrl+K opens the command palette, whose Ask Yumdrake entry opens the assistant. The key comes from the hint the
 * palette's own button shows, so the test does not depend on the browser's platform.
 */
async function pressAskShortcut(page: Page) {
  const hint = await page.getByRole('button', { name: /^Search/ }).locator('kbd').innerText()
  await page.keyboard.press(hint.includes('⌘') ? 'Meta+K' : 'Control+K')
  await page.getByRole('combobox', { name: 'Search pages, jobs, services, runs and actions' }).fill('Ask Yumdrake')
  await expect(page.getByRole('option', { name: /^Ask Yumdrake/ })).toBeVisible()
  await page.keyboard.press('Enter')
}

async function ask(page: Page, question: string) {
  const composer = panelOf(page).getByLabel('Ask the assistant')
  await composer.fill(question)
  await composer.press('Enter')
}

/** The administrator's Assistant page, section Limits: sets one budget field and saves. */
async function saveBudgetField(page: Page, label: string, value: string) {
  await page.goto(`${baseURL}/admin/assistant?tab=settings&section=limits`)
  const field = page.getByLabel(label, { exact: true })
  await expect(field).toBeVisible()
  await field.fill(value)
  await page.getByRole('button', { name: 'Save', exact: true }).click()
  await expect(page.getByText('Settings saved')).toBeVisible()
}

test('explain a failed run and follow a citation', async ({ page }) => {
  // Product bug: the assistant's cite and card events carry the citation and the card at the top level, but web/src/features/assistant/stream.ts
  // reads event.citation and event.card, so the panel crashes ("Cannot read properties of undefined (reading 'n')"). Remove this line when it is fixed;
  // the scenario passed with that one line of stream.ts changed.
  const watch = await signedIn(page, people.asker)
  await page.goto(`${baseURL}/runs/${failedRun}`)
  await page.getByRole('button', { name: 'Explain failure' }).click()

  const panel = panelOf(page)
  await expect(panel.getByText('Explain why this run failed.')).toBeVisible()
  // What it read is one collapsed line; opened, it lists the steps in plain words.
  await panel.getByRole('button', { name: /^Read 2 sources/ }).click()
  await expect(panel.getByText(`Read the log of run #${failedRun}`)).toBeVisible()
  await expect(panel.getByText(/never reported them healthy/)).toBeVisible()

  await panel.getByRole('button', { name: 'Citation 1' }).first().click()
  const marked = page.getByRole('region', { name: 'Console' }).locator('.con-ln[aria-current="true"]')
  await expect(marked).toBeVisible()
  await expect(marked).toContainText('target group reports unhealthy')
  await watch.assertClean(page)
})

test('plan summary on an approval', async ({ page }) => {
  const watch = await signedIn(page, people.asker)
  await page.goto(`${baseURL}/runs/${approvalRun}`)
  await expect(page.getByRole('heading', { name: /^Run #\d+/ }).getByText('Waiting for approval')).toBeVisible()
  const approve = page.getByRole('button', { name: 'Approve', exact: true })
  await expect(approve).toBeEnabled()

  const card = page.getByRole('region', { name: 'Plan summary' })
  await card.getByRole('button', { name: 'Summarise this plan' }).click()
  await expect(card.getByRole('note')).toContainText('Medium risk')
  await expect(card).toContainText('rolls backend-api to a new version in production')
  await expect(card.getByText('Written by the assistant from the plan and run history. It does not approve.')).toBeVisible()

  // The summary approved nothing: the run still waits and its button is still there.
  await expect(approve).toBeEnabled()
  await expect(page.getByRole('heading', { name: /^Run #\d+/ }).getByText('Waiting for approval')).toBeVisible()
  await watch.assertClean(page)
})

test('ask on Overview', async ({ page }) => {
  const watch = await signedIn(page, people.asker)
  await page.goto(`${baseURL}/`)
  await expect(page.getByRole('button', { name: /^Ask Yumdrake/ })).toBeVisible()
  await pressAskShortcut(page)

  const panel = panelOf(page)
  await expect(panel).toBeVisible()
  await expect(panel.getByText('Reads with your permissions · read-only')).toBeVisible()
  await ask(page, 'How are things going?')
  await expect(panel.getByText('How are things going?')).toBeVisible()
  await expect(panel.getByText(defaultAnswer)).toBeVisible()
  await watch.assertClean(page)
})

test('the panel shows the start state, the answering state and the history', async ({ page }) => {
  const watch = await signedIn(page, people.asker)
  await page.goto(`${baseURL}/runs/${failedRun}`)
  await page.getByRole('button', { name: /^Ask Yumdrake/ }).click()
  const panel = panelOf(page)

  // Start: where the person is, suggestions with a note, and the read-only footer with today's meter.
  await expect(panel.getByText('Looking at')).toBeVisible()
  await expect(panel.getByText(`Run #${failedRun}`, { exact: true })).toBeVisible()
  await expect(panel.getByRole('heading', { name: 'What do you want to know about this run?' })).toBeVisible()
  await expect(panel.getByRole('button', { name: /Why did this run fail\?/ })).toBeVisible()
  await expect(panel.getByText('Reads with your permissions · read-only')).toBeVisible()
  await expect(panel.getByRole('meter', { name: 'Units used today' })).toBeVisible()

  // Answering: hold the stream back so Stop can be seen; it leaves when the answer ends.
  await page.route('**/api/v1/assistant/chat', async (route) => {
    await new Promise((resolve) => setTimeout(resolve, 1500))
    await route.continue()
  })
  await ask(page, 'How are things going?')
  await expect(panel.getByRole('button', { name: 'Stop' })).toBeVisible()
  await expect(panel.getByText(defaultAnswer)).toBeVisible()
  await expect(panel.getByRole('button', { name: 'Stop' })).toHaveCount(0)
  await page.unroute('**/api/v1/assistant/chat')

  // History: the conversation is listed with where it was asked, and opens again.
  await panel.getByRole('button', { name: 'Recent conversations' }).click()
  await expect(panel.getByRole('heading', { name: 'Recent conversations' })).toBeVisible()
  const row = panel.getByRole('listitem').filter({ hasText: 'How are things going?' }).first()
  await expect(row).toContainText(`Run #${failedRun}`)
  await row.getByRole('button', { name: /How are things going\?/ }).click()
  await expect(panel.getByText(defaultAnswer)).toBeVisible()
  await watch.assertClean(page)
})

test('confirm a rerun_failed card', async ({ page }) => {
  // Product bug: the assistant's cite and card events carry the citation and the card at the top level, but web/src/features/assistant/stream.ts
  // reads event.citation and event.card, so the panel crashes ("Cannot read properties of undefined (reading 'n')"). Remove this line when it is fixed;
  // the scenario passed with that one line of stream.ts changed.
  const watch = await signedIn(page, people.asker)
  await page.goto(`${baseURL}/runs/${failedRun}`)
  await page.getByRole('button', { name: /^Ask Yumdrake/ }).click()
  await ask(page, 'Please re-run the failed service.')

  const panel = panelOf(page)
  await expect(panel.getByText('Review the card and confirm it.')).toBeVisible()
  // The card says what it would do and as whom, and the answer ends with its rating, copy and cost line.
  await expect(panel.getByText('Runs as you')).toBeVisible()
  await expect(panel.getByRole('group', { name: 'Action details' }).getByText(`#${failedRun}`)).toBeVisible()
  await expect(panel.getByRole('button', { name: 'Helpful', exact: true })).toBeVisible()
  await expect(panel.getByRole('button', { name: 'Copy' })).toBeVisible()
  await panel.getByRole('button', { name: 'Review and confirm' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByRole('button', { name: 'Re-run failed' }).click()

  await expect(panel.getByText(/^Run #\d+ started$/)).toBeVisible()
  await panel.getByRole('link', { name: 'View run' }).click()
  await expect(page).toHaveURL(/\/runs\/\d+$/)
  expect(page.url()).not.toContain(`/runs/${failedRun}`)
  await expect(page.getByText('via assistant')).toBeVisible()
  await watch.assertClean(page)
})

test('a person without use_assistant sees no assistant', async ({ page }) => {
  const watch = await signedIn(page, people.reader)
  await page.goto(`${baseURL}/runs/${failedRun}`)
  await expect(page.getByRole('heading', { name: /^Run #\d+/ })).toBeVisible()
  await expect(page.getByRole('button', { name: /^Ask Yumdrake/ })).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Explain failure' })).toHaveCount(0)

  // The shortcut opens the command palette, which offers no Ask Yumdrake entry to this person.
  await page.keyboard.press('Control+K')
  await page.getByRole('combobox', { name: 'Search pages, jobs, services, runs and actions' }).fill('Ask Yumdrake')
  await expect(page.getByRole('option', { name: /^Ask Yumdrake/ })).toHaveCount(0)
  await page.keyboard.press('Escape')
  await expect(panelOf(page)).toHaveCount(0)
  await watch.assertClean(page)
})

test('the admin page saves and is audited', async ({ page }) => {
  const watch = await signedIn(page, people.admin)
  await page.goto(`${baseURL}/admin`)
  await expect(page.getByRole('tab', { name: 'Assistant' })).toBeVisible()
  await saveBudgetField(page, 'Per answer', '50000')

  await page.getByRole('tab', { name: 'Audit log' }).click()
  const audit = page.getByRole('table', { name: 'Audit log' })
  await expect(audit.getByRole('row').filter({ hasText: 'assistant.settings.update' }).first()).toBeVisible()
  await watch.assertClean(page)
})

test('the admin sees usage, people and activity', async ({ page }) => {
  const watch = await signedIn(page, people.admin)
  // The tests above asked questions this month, so every tab has rows.
  await page.goto(`${baseURL}/admin/assistant`)
  await expect(page.getByRole('tab', { name: 'Overview', selected: true })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Spend per day' })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'What people ask' })).toBeVisible()

  await page.getByRole('tab', { name: 'Usage' }).click()
  await expect(page).toHaveURL(/tab=usage/)
  await expect(page.getByRole('button', { name: 'By person' })).toBeVisible()
  await page.getByRole('button', { name: 'By group' }).click()
  await expect(page.getByText('Groups come from Settings › Access', { exact: false })).toBeVisible()

  await page.getByRole('tab', { name: 'Activity' }).click()
  const activity = page.getByRole('table', { name: 'Assistant activity' })
  await expect(activity.getByRole('row').nth(1)).toBeVisible()
  await expect(page.getByRole('link', { name: 'Export CSV' })).toHaveAttribute('href', /activity\.csv\?period=this_month/)
  await watch.assertClean(page)
})

async function newPage(browser: Browser): Promise<Page> {
  return (await browser.newContext()).newPage()
}

test('budget reached shows the message', async ({ page, browser }) => {
  const watch = await signedIn(page, people.admin)
  await saveBudgetField(page, 'Per person per day', '1000')

  const person = await newPage(browser)
  try {
    const personWatch = await signedIn(person, people.budget)
    await person.goto(`${baseURL}/`)
    await pressAskShortcut(person)
    const panel = panelOf(person)
    // The default answer costs 1 200 units, over the cap of 1 000, so the panel then shows the limit state: a notice with
    // the reset time, a disabled composer and a full meter.
    await ask(person, 'First question')
    await expect(panel.getByText(defaultAnswer)).toBeVisible()
    await expect(panel.getByRole('status')).toContainText("You have used today's allowance")
    await expect(panel.getByRole('status')).toContainText('It resets at')
    await expect(panel.getByLabel('Ask the assistant')).toBeDisabled()
    await expect(panel.getByRole('meter', { name: 'Units used today' })).toHaveAttribute('data-tone', 'bad')
    await personWatch.assertClean(person)
  } finally {
    await person.context().close()
    // The next run of this stack starts clean anyway, but leave the setting as it was.
    await saveBudgetField(page, 'Per person per day', '400000')
  }
  await watch.assertClean(page)
})
