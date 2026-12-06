import { type APIRequestContext, expect, request, test } from '@playwright/test'
import { chooseOption, expectOptions } from './select'

// The demo in a real browser (scripts/demo-check.sh runs this against the demo it started, through
// playwright.demo.config.ts): the deployer signs in with the demo's public sign-in, picks a version in the version
// picker, runs it (it starts at once), sees what the plan changes and watches it succeed. The runner behind it runs the real
// steps against the demo's local AWS. qa is used because the script's API and CLI checks work in dev.

const baseURL = process.env.YUMDRAKE_DEMO_URL ?? ''
const email = 'deployer@demo.yumdrake.test'
const password = 'demo-deployer-password' // public: it is printed in the README

// The deployer through the API, for what a test has to put right before it starts (a run is a deployment, so the
// state it leaves is the next test's starting point) and for what it reads about earlier runs.
async function deployerApi(): Promise<APIRequestContext> {
  const api = await request.newContext({ baseURL, extraHTTPHeaders: { Origin: baseURL } })
  const signedIn = await api.post('/api/v1/auth/login', { data: { email, password } })
  expect(signedIn.ok(), 'the deployer signs in through the API').toBe(true)
  return api
}

async function jobNumber(api: APIRequestContext, jobId: string): Promise<number> {
  const jobs = await (await api.get('/api/v1/jobs')).json()
  const job = jobs.jobs.find((item: { job_id: string }) => item.job_id === jobId)
  expect(job, `the demo has the job ${jobId}`).toBeTruthy()
  return job.id
}

// deployThroughApi runs a job in qa for its one group and waits for the run to end.
async function deployThroughApi(api: APIRequestContext, jobId: string, group: string, service: string, version: string) {
  const planned = await api.post(`/api/v1/jobs/${await jobNumber(api, jobId)}/runs`, {
    data: { environment: 'qa', selection: { [group]: { version, services: { [service]: '' } } }, start: true },
  })
  expect(planned.status(), 'the run is planned and started').toBe(201)
  const { id } = await planned.json()
  await expect
    .poll(async () => (await (await api.get(`/api/v1/runs/${id}`)).json()).state, { timeout: 240_000, intervals: [2000] })
    .toBe('succeeded')
}

// The demo keeps its state between runs of this file, and the first test needs web at 1.4.1 in qa (it deploys 1.4.2,
// so that the plan shows a changed env file): put it there, whatever an earlier run left.
// One sign-in serves the whole file: the demo refuses more than 20 sign-in requests from one source in a window.
let signedInApi: APIRequestContext | undefined
function apiSession(): APIRequestContext {
  if (!signedInApi) throw new Error('the deployer is not signed in through the API')
  return signedInApi
}
test.beforeAll(async () => {
  test.setTimeout(300_000)
  expect(baseURL, 'YUMDRAKE_DEMO_URL must be the address of the running demo').not.toBe('')
  signedInApi = await deployerApi()
  await deployThroughApi(signedInApi, 'deploy-web', 'web', 'web', '1.4.1')
})
test.afterAll(async () => {
  await signedInApi?.dispose()
})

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
  // The folders of the table start closed; a search opens the one that holds the job.
  await page.getByRole('searchbox', { name: 'Find a job' }).fill('Deploy the web frontend')
  await page.getByRole('table', { name: 'Jobs' }).getByRole('link', { name: 'Deploy the web frontend' }).click()
  // A job is addressed by its own id, not by a database number.
  await expect(page).toHaveURL(/\/jobs\/deploy-web$/)
  await page.getByRole('tab', { name: 'Run' }).click()
  await expect(page.getByRole('heading', { name: 'Environment', level: 2 })).toBeVisible()
  await chooseOption(page, page.getByLabel('Environment', { exact: true }), { label: 'qa (preprod)' })

  // The version picker offers the versions the local AWS really holds, the newest first; none is chosen for the person.
  const picker = page.getByLabel('Web frontend version')
  await expectOptions(page, picker, ['Choose a version', '1.4.2 (newest)', '1.4.1'])
  await chooseOption(page, picker, '1.4.2')
  await expect(page.getByText('Web frontend: 1 service at 1.4.2')).toBeVisible()
  await page.getByRole('button', { name: 'Run', exact: true }).click()

  // The run starts at once; its plan shows the change: the version, and which keys of the env file change.
  await expect(page).toHaveURL(/\/runs\/\d+$/)
  const plan = page.locator('.plan-panel')
  await expect(plan).toContainText('1.4.1')
  await expect(plan).toContainText('1.4.2')
  await expect(plan).toContainText('web.env')
  // Not toBeVisible: the demo starts the run at once, and the plan folds away when the run is running.
  await expect(plan.getByText('NEW_FLAG')).toHaveCount(1)

  await expect(page.getByRole('heading', { name: /^Run #\d+/ }).getByText('Succeeded', { exact: true })).toBeVisible({ timeout: 240_000 })
  expect(problems, 'the browser reported errors').toEqual([])
})

test('the deployer deploys the site at a version listed from S3 and the page is published', async ({ page }) => {
  expect(baseURL, 'YUMDRAKE_DEMO_URL must be the address of the running demo').not.toBe('')
  const problems: string[] = []
  page.on('pageerror', (error) => problems.push(`page error: ${error.message}`))

  // Pick a version other than the one published last, so that the run has something to change and the test can be
  // repeated on the same demo.
  const api = apiSession()
  const jobId = await jobNumber(api, 'deploy-site')
  const published = await (await api.get(`/api/v1/runs?job=${jobId}&environment=qa&state=succeeded&limit=1`)).json()
  const live: string | undefined = published.runs[0]?.services[0]?.version
  const builds = ['2.2.0', '2.1.0', '2.0.0']
  const version = builds.find((candidate) => candidate !== live) ?? '2.2.0'

  await page.goto(`${baseURL}/sign-in`)
  await page.getByLabel('Email').fill(email)
  await page.getByLabel('Password').fill(password)
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).not.toHaveURL(/sign-in/)

  await page.goto(`${baseURL}/jobs`)
  await page.getByRole('searchbox', { name: 'Find a job' }).fill('Deploy the site')
  await page.getByRole('table', { name: 'Jobs' }).getByRole('link', { name: 'Deploy the site', exact: true }).click()
  await expect(page).toHaveURL(/\/jobs\/deploy-site$/)
  await page.getByRole('tab', { name: 'Run' }).click()
  await expect(page.getByRole('heading', { name: 'Environment', level: 2 })).toBeVisible()
  await chooseOption(page, page.getByLabel('Environment', { exact: true }), { label: 'qa (preprod)' })

  // The picker lists the folders of the build bucket, which the demo helper put there, the newest first.
  const picker = page.getByLabel('Demo site version')
  await expectOptions(page, picker, ['Choose a version', '2.2.0 (newest)', '2.1.0', '2.0.0'])
  await chooseOption(page, picker, version)
  await expect(page.getByText(`Demo site: 1 service at ${version}`)).toBeVisible()
  await page.getByRole('button', { name: 'Run', exact: true }).click()

  await expect(page).toHaveURL(/\/runs\/\d+$/)
  // The plan says where the site goes, before anything is changed.
  const plan = page.locator('.plan-panel')
  await expect(plan).toContainText('s3://yd-site-demo-qa/qa/site/')
  await expect(page.getByRole('heading', { name: /^Run #\d+/ }).getByText('Succeeded', { exact: true })).toBeVisible({ timeout: 280_000 })
  // Every step of the job ran: two reads, the build, the publish, the invalidation and the check.
  for (const step of ['artifact', 'config', 'build', 'publish', 'clear-cache', 'check']) {
    await expect(page.getByRole('button', { name: new RegExp(`^${step} 1/1 Succeeded`) })).toBeVisible()
  }
  expect(problems, 'the browser reported errors').toEqual([])
})

test('the deployer stops the worker in qa with no version picker, then starts it again', async ({ page }) => {
  expect(baseURL, 'YUMDRAKE_DEMO_URL must be the address of the running demo').not.toBe('')
  const problems: string[] = []
  page.on('pageerror', (error) => problems.push(`page error: ${error.message}`))

  await page.goto(`${baseURL}/sign-in`)
  await page.getByLabel('Email').fill(email)
  await page.getByLabel('Password').fill(password)
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).not.toHaveURL(/sign-in/)

  // Runs only the worker of "Stop services" or "Start services" in qa. Neither job deploys a version, so the Run tab has no picker.
  async function runForWorker(jobTitle: string) {
    await page.goto(`${baseURL}/jobs`)
    await page.getByRole('searchbox', { name: 'Find a job' }).fill(jobTitle)
    await page.getByRole('table', { name: 'Jobs' }).getByRole('link', { name: jobTitle, exact: true }).click()
    await page.getByRole('tab', { name: 'Run' }).click()
    await expect(page.getByRole('heading', { name: 'Environment', level: 2 })).toBeVisible()
    await chooseOption(page, page.getByLabel('Environment', { exact: true }), { label: 'qa (preprod)' })
    await expect(page.getByLabel('Everything version')).toHaveCount(0)
    await page.getByRole('checkbox', { name: 'web', exact: true }).uncheck()
    await page.getByRole('checkbox', { name: 'api', exact: true }).uncheck()
    await expect(page.getByRole('checkbox', { name: 'worker', exact: true })).toBeChecked()
    await page.getByRole('button', { name: 'Run', exact: true }).click()
    await expect(page).toHaveURL(/\/runs\/\d+$/)
    await expect(page.getByRole('heading', { name: /^Run #\d+/ }).getByText('Succeeded', { exact: true })).toBeVisible({ timeout: 240_000 })
  }

  let stopped = false
  let started = false
  try {
    await runForWorker('Stop services')
    stopped = true
    await runForWorker('Start services')
    started = true
  } finally {
    if (stopped && !started) {
      // A failed assertion must not leave the demo's worker stopped: start it through the API, as the signed-in deployer.
      const jobs = await (await page.request.get(`${baseURL}/api/v1/jobs`)).json()
      const job = jobs.jobs.find((item: { job_id: string }) => item.job_id === 'start-services')
      await page.request.post(`${baseURL}/api/v1/jobs/${job.id}/runs`, {
        headers: { Origin: baseURL },
        data: { environment: 'qa', selection: { all: { services: { worker: '' } } }, start: true },
      })
    }
  }
  expect(problems, 'the browser reported errors').toEqual([])
})

test('the viewer finds a guide by search, follows a step to the reference and comes back, and the old address still works', async ({ page }) => {
  expect(baseURL, 'YUMDRAKE_DEMO_URL must be the address of the running demo').not.toBe('')
  const problems: string[] = []
  page.on('pageerror', (error) => problems.push(`page error: ${error.message}`))

  await page.goto(`${baseURL}/sign-in`)
  await page.getByLabel('Email').fill('viewer@demo.yumdrake.test')
  await page.getByLabel('Password').fill('demo-viewer-password') // public: it is printed in the README
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).not.toHaveURL(/sign-in/)

  const nav = page.getByRole('navigation', { name: 'Main' })
  await nav.getByRole('link', { name: 'How-to', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'What do you want to do?', level: 1 })).toBeVisible()

  await page.getByRole('searchbox', { name: /Search guides/ }).fill('release')
  await page.getByRole('link', { name: /Build a release from several jobs/ }).first().click()
  await expect(page.getByRole('heading', { name: 'Build a release from several jobs', level: 1 })).toBeVisible()

  await page.getByRole('navigation', { name: 'Steps and blocks in this guide' }).getByRole('link', { name: 'run-job' }).click()
  await expect(page).toHaveURL(/\/reference\/run-job$/)
  await expect(page.getByRole('heading', { name: 'run-job', level: 2 })).toBeVisible()

  await page.getByRole('navigation', { name: 'Guides that use it' }).getByRole('link', { name: 'Build a release from several jobs' }).click()
  await expect(page.getByRole('heading', { name: 'Build a release from several jobs', level: 1 })).toBeVisible()

  // The sidebar has its own entry for the reference, with a filter.
  await nav.getByRole('link', { name: 'Steps and blocks' }).click()
  await page.getByRole('searchbox', { name: /Filter steps and blocks/ }).fill('run-job')
  await expect(page.getByRole('navigation', { name: 'Steps and blocks list' }).getByRole('link', { name: /^run-job/ })).toBeVisible()

  // The screen used to be one document: its old #heading address lands on the heading of the YAML guide.
  await page.goto(`${baseURL}/how-to#jobs`)
  await expect(page).toHaveURL(/\/how-to\/write-the-yaml-files#jobs$/)
  await expect(page.getByRole('heading', { name: 'Jobs', exact: true })).toBeInViewport()
  expect(problems, 'the browser reported errors').toEqual([])
})
