import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { Route, Routes } from 'react-router-dom'
import { beforeEach, describe, expect, it } from 'vitest'
import { adminMe, delayNext, failNext, jobManagerMe, mockState, requests, server, viewerMe } from '../../test/server'
import { renderApp } from '../../test/render'
import { JobsPage } from './JobsPage'

function renderJobs(me = adminMe, route = '/jobs') {
  return renderApp(
    <Routes>
      <Route path="/jobs" element={<JobsPage />} />
      <Route path="/jobs/:id" element={<p>Job page opened</p>} />
    </Routes>,
    { route, me },
  )
}

const tile = (name: string) => screen.getByRole('button', { name: new RegExp(`^${name}\\b`) })
const headline = () => screen.getByRole('heading', { level: 2, name: /^Jobs/ })

// A folder's heading row is the one whose single cell spans the table.
const groupRows = () => screen.queryAllByRole('row').filter((row) => row.querySelector('td[colspan]'))
const groupRow = (name: string) => {
  const found = groupRows().find((row) => row.textContent?.startsWith(name))
  if (!found) throw new Error(`No group row for ${name}`)
  return found
}
const groupToggle = (name: string) => screen.getByRole('button', { name: new RegExp(`^Jobs in ${name},`) })
const jobTiles = () => screen.queryByRole('group', { name: 'Jobs in this folder' })
const card = (name: string) => screen.getByRole('article', { name })
const sections = () => screen.queryAllByRole('region')
const section = (name: string) => screen.getByRole('region', { name })
const viewSwitch = () => screen.getByRole('group', { name: 'Show jobs as' })

/** Waits for the list, then opens every folder of the table: they start closed. */
async function openAllGroups(user = userEvent.setup()) {
  await screen.findByRole('group', { name: 'Folders' })
  // Opening a folder shows its subfolders, closed, so go on until none is left closed.
  for (;;) {
    const closed = screen.queryAllByRole('button', { name: /^Jobs in / }).find((toggle) => toggle.getAttribute('aria-expanded') === 'false')
    if (!closed) break
    await user.click(closed)
  }
}

const jobRowOf = (title: string) => screen.getByRole('link', { name: title }).closest('tr') as HTMLElement

/** The shape of a real install: Dev (own job; Sig_Turn, TSL, VJ_VJE below it) and Int. */
function useDevIntShape() {
  const state = mockState()
  const template = state.jobs[0]!
  state.folders = [
    { id: 10, name: 'Dev', parent_id: null, path: ['Dev'] },
    { id: 11, name: 'Int', parent_id: null, path: ['Int'] },
    { id: 12, name: 'Sig_Turn', parent_id: 10, path: ['Dev', 'Sig_Turn'] },
    { id: 13, name: 'TSL', parent_id: 10, path: ['Dev', 'TSL'] },
    { id: 14, name: 'VJ_VJE', parent_id: 10, path: ['Dev', 'VJ_VJE'] },
  ]
  const make = (n: number, title: string, folder_id: number, folder: string) => ({
    ...template,
    id: 100 + n,
    job_id: `job-${n}`,
    title,
    folder_id,
    folder,
  })
  let n = 0
  state.jobs = [
    make(++n, 'Dev own job', 10, 'Dev'),
    make(++n, 'Sig job', 12, 'Dev/Sig_Turn'),
    ...[1, 2, 3, 4].map((i) => make(++n, `TSL job ${i}`, 13, 'Dev/TSL')),
    ...[1, 2].map((i) => make(++n, `VJ job ${i}`, 14, 'Dev/VJ_VJE')),
    ...[1, 2, 3].map((i) => make(++n, `Int job ${i}`, 11, 'Int')),
  ]
}
const folderButtons = () => screen.getAllByRole('button', { name: /^Jobs in / }).map((button) => button.getAttribute('aria-label'))

describe('JobsPage', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  it('groups jobs under their folders with counts and a count line', async () => {
    renderJobs()
    await openAllGroups()
    expect(screen.getByRole('link', { name: 'Backend and microservices' })).toBeInTheDocument()
    expect(screen.getByText(/4 jobs in 5 folders/)).toBeInTheDocument()
    expect(groupRow('Backend').textContent).toMatch(/^Backend2 jobs$/)
    expect(groupRow('Payments')).toHaveTextContent('1 job')
    expect(groupRow('Portal')).toHaveTextContent('1 job')
    expect(groupRow('Releases')).toHaveTextContent('1 job')
    expect(groupRow('Backend').nextElementSibling).toBe(groupRow('Payments'))
    expect(within(jobRowOf('Backend and microservices')).getByText('deploy-backend')).toBeInTheDocument()
  })

  it('shows a job whose folder is not set yet under "No folder yet"', async () => {
    const template = mockState().jobs[0]!
    mockState().jobs.push({ ...template, id: 90, title: 'Fresh job', folder_id: 0, folder: '' })
    renderJobs()
    await openAllGroups()
    expect(groupRow('No folder yet')).toHaveTextContent('1 job')
  })

  it('lists a job registered before jobs had ids with its problems, but not as a link', async () => {
    const template = mockState().jobs[0]!
    mockState().jobs.push({
      ...template,
      id: 91,
      job_id: '',
      title: 'Legacy job',
      path: 'old/legacy.yaml',
      runnable: false,
      problem_count: 1,
      problems: [{ file: 'old/legacy.yaml', line: 1, message: 'missing required field "job"' }],
    })
    renderJobs()
    await openAllGroups()
    expect(screen.queryByRole('link', { name: 'Legacy job' })).not.toBeInTheDocument()
    const row = screen.getByText('Legacy job').closest('tr') as HTMLElement
    expect(within(row).getByRole('img', { name: 'Has problems (1)' })).toBeInTheDocument()
    expect(within(row).queryByRole('link')).not.toBeInTheDocument()
  })

  it('has no State column', async () => {
    renderJobs()
    await openAllGroups()
    expect(screen.queryByRole('columnheader', { name: 'State' })).not.toBeInTheDocument()
  })

  it('links each job to its page', async () => {
    renderJobs()
    await openAllGroups()
    expect(screen.getByRole('link', { name: 'Portal services' })).toHaveAttribute('href', '/jobs/deploy-portal')
  })

  it('shows deploys, approval, state and last run for each job', async () => {
    renderJobs()
    await openAllGroups()
    const backend = within(jobRowOf('Backend and microservices'))
    expect(backend.getByText('1 service')).toBeInTheDocument()
    expect(backend.getByText('prod')).toBeInTheDocument()
    expect(backend.queryByRole('img', { name: /Has problems/ })).not.toBeInTheDocument()
    expect(await backend.findByText('Succeeded')).toBeInTheDocument()
    const portal = within(jobRowOf('Portal services'))
    expect(portal.getByText('2 services')).toBeInTheDocument()
    expect(portal.getByText('None')).toBeInTheDocument()
    expect(portal.getByRole('img', { name: 'Has problems (2)' })).toHaveTextContent('Has problems (2)')
    const billing = within(jobRowOf('Billing service only'))
    expect(billing.getByText('1 service')).toBeInTheDocument()
  })

  it("shows each job's newest run with its status and time, from one request for all jobs", async () => {
    renderJobs()
    await openAllGroups()
    const backend = within(jobRowOf('Backend and microservices'))
    expect(await backend.findByText('Succeeded')).toBeInTheDocument()
    expect(backend.getByText(/ago$/)).toBeInTheDocument()
    expect(within(jobRowOf('Portal services')).getByText('Needs reconciliation')).toBeInTheDocument()
    expect(within(jobRowOf('Billing service only')).getByText('Plan out of date')).toBeInTheDocument()
    const asked = requests.filter((request) => request.path === '/api/v1/runs')
    expect(asked).toHaveLength(1)
    expect(new URLSearchParams(asked[0]!.search).has('job')).toBe(false)
  })

  it('says a job that never ran has no runs yet', async () => {
    renderJobs()
    await openAllGroups()
    const link = screen.getByRole('link', { name: 'release/yumdrake.yaml' })
    expect(await within(link.closest('tr') as HTMLElement).findByText('No runs yet')).toBeInTheDocument()
  })

  it('says "No recent runs" for a job that has none in the newest runs, when older runs exist', async () => {
    const template = mockState().runs.find((run) => run.id === 109)!
    for (let index = 0; index < 100; index += 1) {
      mockState().runs.push({ ...template, id: 400 + index })
    }
    renderJobs()
    await openAllGroups()
    expect(await within(jobRowOf('Portal services')).findByText('No recent runs')).toBeInTheDocument()
    expect(within(jobRowOf('Backend and microservices')).getByText('Succeeded')).toBeInTheDocument()
  })

  const lastRunChoices = async () => {
    await userEvent.click(within(screen.getByRole('group', { name: 'Filter and sort' })).getByRole('button', { name: 'Last run' }))
    return within(screen.getByRole('dialog', { name: 'Last run' })).getAllByRole('checkbox').map((box) => box.closest('label')?.textContent ?? '')
  }

  it('words the filter choice for jobs without a run like their rows: "No runs yet"', async () => {
    renderJobs()
    await openAllGroups()
    await screen.findAllByText('No runs yet')
    expect((await lastRunChoices()).filter((text) => text.startsWith('No '))).toEqual([expect.stringMatching(/^No runs yet/)])
  })

  it('words that choice "No recent runs" when older runs exist', async () => {
    const template = mockState().runs.find((run) => run.id === 109)!
    for (let index = 0; index < 100; index += 1) {
      mockState().runs.push({ ...template, id: 400 + index })
    }
    renderJobs()
    await openAllGroups()
    await screen.findAllByText('No recent runs')
    expect((await lastRunChoices()).filter((text) => text.startsWith('No '))).toEqual([expect.stringMatching(/^No recent runs/)])
  })

  it('still lists the jobs when the runs cannot be loaded', async () => {
    failNext('GET', '/api/v1/runs', 500, 'internal')
    renderJobs()
    await openAllGroups()
    expect(screen.getByRole('link', { name: 'Portal services' })).toBeInTheDocument()
    await waitFor(() => expect(within(jobRowOf('Portal services')).getByText('Not available')).toBeInTheDocument())
  })

  it('says a job that was never read cannot run, deploys no services and needs no approval', async () => {
    renderJobs()
    await openAllGroups()
    const link = screen.getByRole('link', { name: 'release/yumdrake.yaml' })
    const row = within(link.closest('tr') as HTMLElement)
    expect(row.getByRole('img', { name: 'Has problems' })).toBeInTheDocument()
    expect(row.getByText('0 services')).toBeInTheDocument()
    expect(row.getByText('None')).toBeInTheDocument()
    expect(row.queryByText('Not available')).not.toBeInTheDocument()
  })

  it('shows None for approval when the server sends no labels', async () => {
    server.use(
      http.get('/api/v1/jobs', () =>
        HttpResponse.json({
          jobs: mockState().jobs.map((job) => ({ ...job, services: 1, approval_labels: null })),
        }),
      ),
    )
    renderJobs()
    await openAllGroups()
    const row = within(jobRowOf('Backend and microservices'))
    expect(row.getByText('None')).toBeInTheDocument()
  })

  it('narrows by title and by id when searching', async () => {
    const user = userEvent.setup()
    renderJobs()
    await openAllGroups()
    await user.type(screen.getByRole('searchbox', { name: 'Find a job' }), 'billing')
    expect(screen.getByRole('link', { name: 'Billing service only' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Portal services' })).not.toBeInTheDocument()
    expect(groupRows().map((row) => row.textContent)).toEqual(['Backend1 job', 'Payments1 job'])
    await user.clear(screen.getByRole('searchbox', { name: 'Find a job' }))
    await user.type(screen.getByRole('searchbox', { name: 'Find a job' }), 'deploy-portal')
    expect(screen.getByRole('link', { name: 'Portal services' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Billing service only' })).not.toBeInTheDocument()
  })

  it('says no job matches a search and what to do', async () => {
    const user = userEvent.setup()
    renderJobs()
    await openAllGroups()
    await user.type(screen.getByRole('searchbox', { name: 'Find a job' }), 'zzz')
    expect(screen.getByText('No job matches your search')).toBeInTheDocument()
    expect(screen.getByText(/Clear the search/)).toBeInTheDocument()
  })

  it.each<[string, () => void]>([
    [
      'shows a big tile per folder with its name and job count',
      async () => {
        renderJobs()
        await openAllGroups()
        expect(tile('Backend')).toHaveTextContent('2 jobs')
        expect(tile('Portal')).toHaveTextContent('1 job')
        expect(tile('Releases')).toHaveTextContent('1 job')
        expect(screen.queryByRole('combobox', { name: 'Folder' })).not.toBeInTheDocument()
        expect(headline()).toHaveTextContent(/^Jobs$/)
      },
    ],
    [
      'shows only top-level folders at first and hides folders with no jobs',
      async () => {
        renderJobs()
        await openAllGroups()
        const tiles = within(screen.getByRole('group', { name: 'Folders' })).getAllByRole('button')
        expect(tiles.map((button) => button.getAttribute('aria-label'))).toEqual(['Backend, 2 jobs', 'Portal, 1 job', 'Releases, 1 job'])
      },
    ],
  ])('%s', (_name, check) => check());

  it.each<[string, () => void]>([
    [
      'shows the subfolders of the open folder as tiles',
      async () => {
        const user = userEvent.setup()
        renderJobs()
        await openAllGroups()
        await user.click(tile('Backend'))
        const tiles = within(screen.getByRole('group', { name: 'Folders' })).getAllByRole('button')
        expect(tiles.map((button) => button.getAttribute('aria-label'))).toEqual(['Payments, 1 job'])
        await user.click(tile('Payments'))
        expect(headline()).toHaveTextContent('Jobs / Backend / Payments')
      },
    ],
    [
      'opens a folder from its tile: the address, the table and the headline follow',
      async () => {
        const user = userEvent.setup()
        const { location } = renderJobs()
        await openAllGroups()
        await user.click(tile('Portal'))
        expect(location().search).toBe('?folder=Portal')
        expect(headline()).toHaveTextContent('Jobs / Portal')
        expect(screen.getByRole('link', { name: 'Portal services' })).toBeInTheDocument()
        expect(screen.queryByRole('link', { name: 'Billing service only' })).not.toBeInTheDocument()
        expect(groupRows()).toHaveLength(0)
      },
    ],
  ])('%s', (_name, check) => check());

  it('makes every level of the path a link to that level', async () => {
    renderJobs(adminMe, '/jobs?folder=Backend/Payments')
    await screen.findByRole('link', { name: 'Billing service only' })
    const links = within(headline()).getAllByRole('link')
    expect(links.map((link) => [link.textContent, link.getAttribute('href')])).toEqual([
      ['Jobs', '/jobs'],
      ['Backend', '/jobs?folder=Backend'],
      ['Payments', '/jobs?folder=Backend/Payments'],
    ])
  })

  it('lists the open folder\'s own jobs and its subfolders as closed rows', async () => {
    const user = userEvent.setup()
    renderJobs(adminMe, '/jobs?folder=Backend')
    await screen.findByRole('link', { name: 'Backend and microservices' })
    expect(screen.queryByRole('link', { name: 'Billing service only' })).not.toBeInTheDocument()
    expect(groupToggle('Payments')).toHaveAttribute('aria-expanded', 'false')
    await user.click(groupToggle('Payments'))
    expect(screen.getByRole('link', { name: 'Billing service only' })).toBeInTheDocument()
    await user.click(groupToggle('Payments'))
    expect(screen.queryByRole('link', { name: 'Billing service only' })).not.toBeInTheDocument()
  })

  it('finds a nested folder with a space in its name, whatever the case of the address', async () => {
    mockState().folders.push({ id: 6, name: 'Release Notes', parent_id: 3, path: ['Releases', 'Release Notes'] })
    const template = mockState().jobs[0]!
    mockState().jobs.push({ ...template, id: 92, job_id: 'publish-notes', title: 'Publish notes', folder_id: 6, folder: 'Releases/Release Notes' })
    const user = userEvent.setup()
    const { location } = renderJobs(adminMe, '/jobs?folder=releases/release%20NOTES')
    expect(await screen.findByRole('link', { name: 'Publish notes' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Portal services' })).not.toBeInTheDocument()
    expect(headline()).toHaveTextContent('Jobs / Releases / Release Notes')
    expect(within(headline()).getByRole('link', { name: 'Release Notes' })).toHaveAttribute('href', '/jobs?folder=Releases/Release%20Notes')
    await user.click(within(headline()).getByRole('link', { name: 'Releases' }))
    expect(location().search).toBe('?folder=Releases')
  })

  it('says so when the address names a folder that does not exist, and shows every job', async () => {
    renderJobs(adminMe, '/jobs?folder=2')
    expect(await screen.findByText(/There is no folder “2”/)).toBeInTheDocument()
    expect(groupRows()).toHaveLength(3)
  })

  it('goes back to all jobs from the Jobs link in the headline', async () => {
    const user = userEvent.setup()
    const { location } = renderJobs(adminMe, '/jobs?folder=Portal')
    await screen.findByRole('link', { name: 'Portal services' })
    await user.click(within(headline()).getByRole('link', { name: 'Jobs' }))
    expect(location().search).toBe('')
    expect(groupRows()).toHaveLength(3)
  })

  it('searches within the open folder', async () => {
    const user = userEvent.setup()
    renderJobs(adminMe, '/jobs?folder=Backend')
    await screen.findByRole('link', { name: 'Backend and microservices' })
    await user.type(screen.getByRole('searchbox', { name: 'Find a job' }), 'portal')
    expect(screen.getByText('No job matches your search')).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Portal services' })).not.toBeInTheDocument()
  })

  it('says an empty folder has no jobs yet', async () => {
    renderJobs(adminMe, '/jobs?folder=Archive')
    expect(await screen.findByText('No jobs in this folder yet')).toBeInTheDocument()
    expect(screen.queryByText('No job matches your search')).not.toBeInTheDocument()
  })

  it('has no folder picker in the Add job form and says the folder comes from the YAML', async () => {
    const user = userEvent.setup()
    renderJobs(adminMe, '/jobs?folder=Portal')
    await screen.findByRole('link', { name: 'Portal services' })
    await user.click(screen.getByRole('button', { name: 'Add job' }))
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument()
    expect(screen.getByText(/The job's folder comes from the folder line in its YAML/)).toBeInTheDocument()
  })

  it.each<[string, () => void]>([
    [
      'shows no buttons and no folder selects, and requests nothing it may not, without manage_jobs',
      async () => {
        renderJobs(viewerMe)
        await openAllGroups()
        expect(screen.queryByRole('button', { name: 'Add job' })).not.toBeInTheDocument()
        expect(screen.queryByRole('button', { name: 'New folder' })).not.toBeInTheDocument()
        expect(screen.queryByRole('combobox', { name: /Folder for/ })).not.toBeInTheDocument()
        expect(requests.filter((request) => request.method !== 'GET')).toEqual([])
        expect(requests.filter((request) => request.status === 403)).toEqual([])
      },
    ],
    [
      'shows Add job but no New folder button and no move select with manage_jobs',
      async () => {
        renderJobs(jobManagerMe)
        await openAllGroups()
        expect(screen.getByRole('button', { name: 'Add job' })).toBeInTheDocument()
        expect(screen.queryByRole('button', { name: 'New folder' })).not.toBeInTheDocument()
        expect(screen.queryByRole('combobox', { name: /Folder for/ })).not.toBeInTheDocument()
        expect(screen.queryByRole('columnheader', { name: 'Folder' })).not.toBeInTheDocument()
      },
    ],
  ])('%s', (_name, check) => check());

  it('adds a job and opens its page', async () => {
    const user = userEvent.setup()
    const { location } = renderJobs()
    await openAllGroups()
    await user.click(screen.getByRole('button', { name: 'Add job' }))
    await user.type(screen.getByRole('textbox', { name: 'Repository' }), 'example-org/search')
    await user.clear(screen.getByRole('textbox', { name: 'Branch' }))
    await user.type(screen.getByRole('textbox', { name: 'Branch' }), 'main')
    await user.type(screen.getByRole('textbox', { name: 'Path to the job YAML' }), 'deploy/search.yaml')
    await user.click(screen.getByRole('button', { name: 'Read YAML and add job' }))
    expect(await screen.findByText('Job page opened')).toBeInTheDocument()
    const created = mockState().jobs.at(-1)
    expect(created).toMatchObject({ repo: 'example-org/search', branch: 'main', path: 'deploy/search.yaml' })
    const posted = requests.find((request) => request.method === 'POST' && request.path === '/api/v1/jobs')
    expect(posted?.body).toEqual({ repo: 'example-org/search', branch: 'main', path: 'deploy/search.yaml' })
    expect(location().pathname).toBe('/jobs/search')
  })

  it.each<[string, () => void]>([
    [
      'says a file that is already a job is registered, and keeps what was typed',
      async () => {
        const user = userEvent.setup()
        renderJobs()
        await openAllGroups()
        await user.click(screen.getByRole('button', { name: 'Add job' }))
        await user.type(screen.getByRole('textbox', { name: 'Repository' }), 'example-org/deploy-jobs')
        await user.type(screen.getByRole('textbox', { name: 'Path to the job YAML' }), 'jobs/deploy-backend.yaml')
        await user.click(screen.getByRole('button', { name: 'Read YAML and add job' }))
        expect(await screen.findByText(/is already registered/)).toBeInTheDocument()
        expect(screen.getByRole('textbox', { name: 'Repository' })).toHaveValue('example-org/deploy-jobs')
      },
    ],
    [
      'shows the problems of a file that cannot be registered and keeps what was typed',
      async () => {
        const user = userEvent.setup()
        renderJobs()
        await openAllGroups()
        await user.click(screen.getByRole('button', { name: 'Add job' }))
        await user.type(screen.getByRole('textbox', { name: 'Repository' }), 'example-org/deploy-jobs')
        await user.type(screen.getByRole('textbox', { name: 'Path to the job YAML' }), 'jobs/broken.yaml')
        await user.click(screen.getByRole('button', { name: 'Read YAML and add job' }))
        expect(await screen.findByText(/must be a readable job file with a valid job id/)).toBeInTheDocument()
        expect(screen.getByText(/missing required field "job"/)).toBeInTheDocument()
        expect(screen.getByRole('textbox', { name: 'Path to the job YAML' })).toHaveValue('jobs/broken.yaml')
        expect(mockState().jobs.some((job) => job.path === 'jobs/broken.yaml')).toBe(false)
      },
    ],
  ])('%s', (_name, check) => check());

  it('shows a field error on its field', async () => {
    const user = userEvent.setup()
    renderJobs()
    await openAllGroups()
    await user.click(screen.getByRole('button', { name: 'Add job' }))
    await user.type(screen.getByRole('textbox', { name: 'Repository' }), 'not a repo')
    await user.type(screen.getByRole('textbox', { name: 'Path to the job YAML' }), 'jobs/x.yaml')
    await user.click(screen.getByRole('button', { name: 'Read YAML and add job' }))
    const field = screen.getByRole('textbox', { name: 'Repository' })
    await waitFor(() => expect(field).toBeInvalid())
    expect(field).toHaveAccessibleDescription(/must look like owner\/name/)
  })

  it('shows a refusal from the server next to the form', async () => {
    const user = userEvent.setup()
    renderJobs()
    await openAllGroups()
    await user.click(screen.getByRole('button', { name: 'Add job' }))
    await user.type(screen.getByRole('textbox', { name: 'Repository' }), 'example-org/search')
    await user.type(screen.getByRole('textbox', { name: 'Path to the job YAML' }), 'deploy/search.yaml')
    failNext('POST', '/api/v1/jobs', 403, 'forbidden', 'You do not have permission to do this')
    await user.click(screen.getByRole('button', { name: 'Read YAML and add job' }))
    expect(await screen.findByText('You do not have permission to do this')).toBeInTheDocument()
  })

  it('keeps every folder of the table closed until it is clicked', async () => {
    const user = userEvent.setup()
    renderJobs()
    await screen.findByRole('group', { name: 'Folders' })
    expect(groupRows()).toHaveLength(3)
    expect(screen.queryByRole('link', { name: 'Portal services' })).not.toBeInTheDocument()
    expect(groupToggle('Portal')).toHaveAttribute('aria-expanded', 'false')
    await user.click(groupToggle('Portal'))
    expect(groupToggle('Portal')).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByRole('link', { name: 'Portal services' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Backend and microservices' })).not.toBeInTheDocument()
    await user.click(groupToggle('Portal'))
    expect(screen.queryByRole('link', { name: 'Portal services' })).not.toBeInTheDocument()
  })

  it('shows no strip of job tiles above the table in an open folder', async () => {
    renderJobs(adminMe, '/jobs?folder=Portal')
    await screen.findByRole('link', { name: 'Portal services' })
    expect(jobTiles()).not.toBeInTheDocument()
    expect(screen.getByRole('table', { name: 'Jobs' })).toBeInTheDocument()
  })

  it('shows the table by default with Table pressed', async () => {
    renderJobs()
    await screen.findByRole('group', { name: 'Folders' })
    expect(within(viewSwitch()).getByRole('button', { name: 'Table' })).toHaveAttribute('aria-pressed', 'true')
    expect(within(viewSwitch()).getByRole('button', { name: 'Tiles' })).toHaveAttribute('aria-pressed', 'false')
    expect(screen.getByRole('table', { name: 'Jobs' })).toBeInTheDocument()
    expect(sections()).toHaveLength(0)
  })

  it('shows one section per folder with a card per job when Tiles is chosen, and puts view=tiles in the address', async () => {
    const user = userEvent.setup()
    const { location } = renderJobs()
    await screen.findByRole('group', { name: 'Folders' })
    await user.click(within(viewSwitch()).getByRole('button', { name: 'Tiles' }))
    expect(location().search).toBe('?view=tiles')
    expect(within(viewSwitch()).getByRole('button', { name: 'Tiles' })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.queryByRole('table', { name: 'Jobs' })).not.toBeInTheDocument()
    expect(sections().map((region) => within(region).getByRole('heading', { level: 2 }).textContent)).toEqual(['Backend', 'Backend / Payments', 'Portal', 'Releases'])
    expect(within(section('Backend')).getByRole('article', { name: 'Backend and microservices' })).toBeInTheDocument()
    expect(within(section('Backend / Payments')).getByRole('article', { name: 'Billing service only' })).toBeInTheDocument()
    expect(within(section('Portal')).getByRole('article', { name: 'Portal services' })).toBeInTheDocument()
    expect(within(section('Portal')).getByRole('heading', { level: 2, name: 'Portal' })).toBeInTheDocument()
    expect(within(section('Portal')).getByText('1 job')).toBeInTheDocument()
    await user.click(within(viewSwitch()).getByRole('button', { name: 'Table' }))
    expect(location().search).toBe('?view=table')
    expect(screen.getByRole('table', { name: 'Jobs' })).toBeInTheDocument()
  })

  it('names each section by its folder even when the folder name has spaces', async () => {
    const state = mockState()
    for (const folder of state.folders) {
      if (folder.name === 'Portal') {
        folder.name = 'Data platform'
        folder.path = ['Data platform']
      }
    }
    for (const job of state.jobs) {
      if (job.folder === 'Portal') job.folder = 'Data platform'
    }
    renderJobs(adminMe, '/jobs?view=tiles')
    await screen.findByRole('article', { name: 'Portal services' })
    expect(within(section('Data platform')).getByRole('article', { name: 'Portal services' })).toBeInTheDocument()
  })

  it('links the card name to the job page and shows the id, services, approval labels and a Run link to the run tab', async () => {
    renderJobs(adminMe, '/jobs?view=tiles')
    await screen.findByRole('article', { name: 'Backend and microservices' })
    const backend = within(card('Backend and microservices'))
    expect(backend.getByRole('link', { name: 'Backend and microservices' })).toHaveAttribute('href', '/jobs/deploy-backend')
    expect(backend.getByText('deploy-backend')).toBeInTheDocument()
    expect(backend.getByText('Deploys 1 service')).toBeInTheDocument()
    expect(backend.getByText('prod')).toBeInTheDocument()
    expect(backend.getByRole('link', { name: 'Run' })).toHaveAttribute('href', '/jobs/deploy-backend?tab=run')
    expect(await backend.findByText('Succeeded')).toBeInTheDocument()
    const portal = within(card('Portal services'))
    expect(portal.getByText('Deploys 2 services')).toBeInTheDocument()
    expect(portal.getByRole('img', { name: 'Has problems (2)' })).toBeInTheDocument()
    expect(portal.queryByText('prod')).not.toBeInTheDocument()
  })

  it('gives a job without a job id a card with no links', async () => {
    const template = mockState().jobs[0]!
    mockState().jobs.push({ ...template, id: 91, job_id: '', title: 'Legacy job', path: 'old/legacy.yaml', repo: 'org/repo', branch: 'main' })
    renderJobs(adminMe, '/jobs?view=tiles')
    await screen.findByRole('article', { name: 'Legacy job' })
    const legacy = within(card('Legacy job'))
    expect(legacy.getByText('Legacy job')).toBeInTheDocument()
    expect(legacy.getByText('org/repo on main')).toBeInTheDocument()
    expect(legacy.queryByRole('link')).not.toBeInTheDocument()
  })

  it('gives a job that is not runnable no Run link', async () => {
    renderJobs(adminMe, '/jobs?view=tiles')
    await screen.findByRole('article', { name: 'Backend and microservices' })
    const release = within(card('release/yumdrake.yaml'))
    expect(release.getByRole('link', { name: 'release/yumdrake.yaml' })).toBeInTheDocument()
    expect(release.queryByRole('link', { name: 'Run' })).not.toBeInTheDocument()
  })

  it('filters the cards with the search and shows the empty message when nothing matches', async () => {
    const user = userEvent.setup()
    renderJobs(adminMe, '/jobs?view=tiles')
    await screen.findByRole('article', { name: 'Backend and microservices' })
    await user.type(screen.getByRole('searchbox', { name: 'Find a job' }), 'portal')
    expect(screen.getAllByRole('article').map((article) => article.getAttribute('aria-label'))).toEqual(['Portal services'])
    expect(sections()).toHaveLength(1)
    await user.clear(screen.getByRole('searchbox', { name: 'Find a job' }))
    await user.type(screen.getByRole('searchbox', { name: 'Find a job' }), 'zzz')
    expect(screen.queryByRole('article')).not.toBeInTheDocument()
    expect(screen.getByText('No job matches your search')).toBeInTheDocument()
  })

  it.each<[string, () => void]>([
    [
      'opens /jobs?view=tiles as tiles, and keeps view=tiles when a folder is opened from a tile or the trail',
      async () => {
        const user = userEvent.setup()
        const { location } = renderJobs(adminMe, '/jobs?view=tiles')
        await screen.findByRole('article', { name: 'Portal services' })
        expect(within(viewSwitch()).getByRole('button', { name: 'Tiles' })).toHaveAttribute('aria-pressed', 'true')
        await user.click(tile('Portal'))
        expect(location().search).toBe('?folder=Portal&view=tiles')
        expect(screen.getAllByRole('article').map((article) => article.getAttribute('aria-label'))).toEqual(['Portal services'])
        // The folder that is already open has no link to itself.
        expect(within(section('Portal')).queryByRole('link', { name: 'Open folder' })).not.toBeInTheDocument()
        await user.click(within(headline()).getByRole('link', { name: 'Jobs' }))
        expect(location().search).toBe('?view=tiles')
      },
    ],
    [
      'links a section to its folder, keeping the view, and keeps the folder when the view changes',
      async () => {
        const user = userEvent.setup()
        const { location } = renderJobs(adminMe, '/jobs?folder=Backend&view=tiles')
        await screen.findByRole('article', { name: 'Backend and microservices' })
        expect(within(headline()).getByRole('link', { name: 'Backend' })).toHaveAttribute('href', '/jobs?folder=Backend&view=tiles')
        const link = within(section('Payments')).getByRole('link', { name: 'Open folder' })
        expect(link).toHaveAttribute('href', '/jobs?folder=Backend/Payments&view=tiles')
        await user.click(within(viewSwitch()).getByRole('button', { name: 'Table' }))
        expect(location().search).toBe('?folder=Backend&view=table')
      },
    ],
  ])('%s', (_name, check) => check());

  it.each<[string, () => void]>([
    [
      'shows the top level as a tree of folders named by their own name',
      async () => {
        useDevIntShape()
        renderJobs()
        await screen.findByRole('group', { name: 'Folders' })
        expect(folderButtons()).toEqual(['Jobs in Dev, 8 jobs', 'Jobs in Int, 3 jobs'])
        expect(screen.queryByRole('button', { name: /Dev \/ TSL/ })).not.toBeInTheDocument()
        expect(screen.queryByRole('link', { name: 'Dev own job' })).not.toBeInTheDocument()
      },
    ],
    [
      'expands a folder into its subfolders and own jobs, and a subfolder into its jobs',
      async () => {
        useDevIntShape()
        const user = userEvent.setup()
        renderJobs()
        await screen.findByRole('group', { name: 'Folders' })
        await user.click(groupToggle('Dev'))
        expect(folderButtons()).toEqual(['Jobs in Dev, 8 jobs', 'Jobs in Sig_Turn, 1 job', 'Jobs in TSL, 4 jobs', 'Jobs in VJ_VJE, 2 jobs', 'Jobs in Int, 3 jobs'])
        expect(screen.getByRole('link', { name: 'Dev own job' })).toBeInTheDocument()
        expect(screen.queryByRole('link', { name: 'TSL job 1' })).not.toBeInTheDocument()
        await user.click(groupToggle('TSL'))
        expect(screen.getAllByRole('link', { name: /^TSL job / })).toHaveLength(4)
        expect(screen.queryByRole('link', { name: 'Sig job' })).not.toBeInTheDocument()
      },
    ],
  ])('%s', (_name, check) => check());

  it('shows the subfolders of an open folder as rows, then its own jobs', async () => {
    useDevIntShape()
    const user = userEvent.setup()
    renderJobs(adminMe, '/jobs?folder=Dev')
    expect(await screen.findByRole('link', { name: 'Dev own job' })).toBeInTheDocument()
    expect(folderButtons()).toEqual(['Jobs in Sig_Turn, 1 job', 'Jobs in TSL, 4 jobs', 'Jobs in VJ_VJE, 2 jobs'])
    expect(screen.queryByRole('link', { name: 'Sig job' })).not.toBeInTheDocument()
    await user.click(groupToggle('Sig_Turn'))
    expect(screen.getByRole('link', { name: 'Sig job' })).toBeInTheDocument()
    expect(screen.queryByRole('checkbox', { name: 'Include subfolders' })).not.toBeInTheDocument()
  })

  it('opens every folder on the way to a search match from the top level and hides the rest', async () => {
    useDevIntShape()
    const user = userEvent.setup()
    renderJobs()
    await screen.findByRole('group', { name: 'Folders' })
    await user.type(screen.getByRole('searchbox', { name: 'Find a job' }), 'TSL job 2')
    expect(screen.getByRole('link', { name: 'TSL job 2' })).toBeInTheDocument()
    expect(groupToggle('Dev')).toHaveAttribute('aria-expanded', 'true')
    expect(groupToggle('TSL')).toHaveAttribute('aria-expanded', 'true')
    expect(folderButtons()).toEqual(['Jobs in Dev, 1 job', 'Jobs in TSL, 1 job'])
  })

  it('opens every folder on the way to a search match inside an open folder', async () => {
    useDevIntShape()
    const user = userEvent.setup()
    renderJobs(adminMe, '/jobs?folder=Dev')
    await screen.findByRole('link', { name: 'Dev own job' })
    await user.type(screen.getByRole('searchbox', { name: 'Find a job' }), 'TSL job 2')
    expect(screen.getByRole('link', { name: 'TSL job 2' })).toBeInTheDocument()
    expect(groupToggle('TSL')).toHaveAttribute('aria-expanded', 'true')
    expect(folderButtons()).toEqual(['Jobs in TSL, 1 job'])
    expect(screen.queryByRole('link', { name: 'Dev own job' })).not.toBeInTheDocument()
  })

  it.each<[string, () => void]>([
    [
      'shows the open folder\'s own section first in tiles, then a section per subfolder with a relative heading',
      async () => {
        useDevIntShape()
        renderJobs(adminMe, '/jobs?folder=Dev&view=tiles')
        await screen.findByRole('article', { name: 'Dev own job' })
        expect(sections().map((region) => within(region).getByRole('heading', { level: 2 }).textContent)).toEqual(['Dev', 'Sig_Turn', 'TSL', 'VJ_VJE'])
        expect(within(section('TSL')).getAllByRole('article')).toHaveLength(4)
        expect(within(section('Dev')).queryByRole('link', { name: 'Open folder' })).not.toBeInTheDocument()
        expect(within(section('TSL')).getByRole('link', { name: 'Open folder' })).toHaveAttribute('href', '/jobs?folder=Dev/TSL&view=tiles')
      },
    ],
    [
      'shows tiles at the top level with the ancestors of a subfolder muted in its heading',
      async () => {
        useDevIntShape()
        renderJobs(adminMe, '/jobs?view=tiles')
        await screen.findByRole('article', { name: 'Dev own job' })
        expect(sections().map((region) => within(region).getByRole('heading', { level: 2 }).textContent)).toEqual(['Dev', 'Dev / Sig_Turn', 'Dev / TSL', 'Dev / VJ_VJE', 'Int'])
        expect(within(section('Dev / TSL')).getByText('Dev /')).toBeInTheDocument()
      },
    ],
  ])('%s', (_name, check) => check());

  it.each<[string, () => void]>([
    [
      'remembers Tiles for the next visit to /jobs',
      async () => {
        const user = userEvent.setup()
        const first = renderJobs()
        await screen.findByRole('group', { name: 'Folders' })
        await user.click(within(viewSwitch()).getByRole('button', { name: 'Tiles' }))
        first.unmount()
        renderJobs()
        await screen.findByRole('group', { name: 'Folders' })
        expect(within(viewSwitch()).getByRole('button', { name: 'Tiles' })).toHaveAttribute('aria-pressed', 'true')
        expect(screen.queryByRole('table', { name: 'Jobs' })).not.toBeInTheDocument()
      },
    ],
    [
      'remembers Table after Tiles was chosen before',
      async () => {
        window.localStorage.setItem('yumdrake.jobs.view', 'tiles')
        const user = userEvent.setup()
        const first = renderJobs()
        await screen.findByRole('group', { name: 'Folders' })
        await user.click(within(viewSwitch()).getByRole('button', { name: 'Table' }))
        first.unmount()
        renderJobs()
        await screen.findByRole('group', { name: 'Folders' })
        expect(screen.getByRole('table', { name: 'Jobs' })).toBeInTheDocument()
      },
    ],
  ])('%s', (_name, check) => check());

  it('lets an explicit view in the address win over the saved choice', async () => {
    window.localStorage.setItem('yumdrake.jobs.view', 'tiles')
    renderJobs(adminMe, '/jobs?view=table')
    await screen.findByRole('group', { name: 'Folders' })
    expect(screen.getByRole('table', { name: 'Jobs' })).toBeInTheDocument()
  })

  it.each<[string, () => void]>([
    [
      'starts the Add job form with the repository and branch set in Admin, General, and an empty path',
      async () => {
        mockState().general = { ...mockState().general, default_job_repo: 'example-org/deploy-jobs', default_job_branch: 'dev' }
        const user = userEvent.setup()
        renderJobs()
        await screen.findByRole('group', { name: 'Folders' })
        await user.click(screen.getByRole('button', { name: 'Add job' }))
        await waitFor(() => expect(screen.getByRole('textbox', { name: 'Repository' })).toHaveValue('example-org/deploy-jobs'))
        expect(screen.getByRole('textbox', { name: 'Branch' })).toHaveValue('dev')
        expect(screen.getByRole('textbox', { name: 'Path to the job YAML' })).toHaveValue('')
        await user.type(screen.getByRole('textbox', { name: 'Path to the job YAML' }), 'deploy/search.yaml')
        await user.click(screen.getByRole('button', { name: 'Read YAML and add job' }))
        expect(await screen.findByText('Job page opened')).toBeInTheDocument()
        const posted = requests.find((request) => request.method === 'POST' && request.path === '/api/v1/jobs')
        expect(posted?.body).toEqual({ repo: 'example-org/deploy-jobs', branch: 'dev', path: 'deploy/search.yaml' })
      },
    ],
    [
      'starts the Add job form empty on main when nothing is set in Admin, General',
      async () => {
        const user = userEvent.setup()
        renderJobs()
        await screen.findByRole('group', { name: 'Folders' })
        await user.click(screen.getByRole('button', { name: 'Add job' }))
        expect(screen.getByRole('textbox', { name: 'Repository' })).toHaveValue('')
        expect(screen.getByRole('textbox', { name: 'Branch' })).toHaveValue('main')
      },
    ],
  ])('%s', (_name, check) => check());

  it('shows a loading state, then the jobs', async () => {
    delayNext('GET', '/api/v1/jobs', 100)
    renderJobs()
    expect(await screen.findByText('Loading')).toBeInTheDocument()
    expect(await screen.findByRole('group', { name: 'Folders' })).toBeInTheDocument()
  })

  it('shows a readable error with a retry when the list cannot be loaded', async () => {
    const user = userEvent.setup()
    failNext('GET', '/api/v1/jobs', 500, 'internal', 'The database is down')
    renderJobs()
    expect(await screen.findByRole('alert')).toHaveTextContent('The database is down')
    await user.click(screen.getByRole('button', { name: 'Try again' }))
    expect(await screen.findByRole('group', { name: 'Folders' })).toBeInTheDocument()
  })

  it('tells a person with nothing yet what to do', async () => {
    mockState().jobs = []
    mockState().folders = []
    renderJobs()
    expect(await screen.findByText('No jobs yet')).toBeInTheDocument()
    expect(screen.getByText(/Add a job from a YAML file in GitHub/)).toBeInTheDocument()
  })
})

describe('JobsPage filter and sort', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  const bar = () => within(screen.getByRole('group', { name: 'Filter and sort' }))
  const tileNames = () => within(screen.getByRole('group', { name: 'Folders' })).getAllByRole('button').map((button) => button.getAttribute('aria-label')?.split(',')[0])
  const sectionNames = () => sections().map((region) => within(region).getByRole('heading', { level: 2 }).textContent)
  const cardNames = (name: string) => within(section(name)).getAllByRole('article').map((article) => article.getAttribute('aria-label'))
  const sortBy = async (user: ReturnType<typeof userEvent.setup>, field: string, direction?: string) => {
    await user.click(bar().getByRole('button', { name: /^Sort:/ }))
    await user.click(screen.getByRole('radio', { name: field }))
    if (direction) await user.click(screen.getByRole('button', { name: direction }))
    await user.keyboard('{Escape}')
  }
  const markProblems = (...titles: string[]) => {
    for (const job of mockState().jobs) if (titles.includes(job.title)) job.problem_count = 1
  }

  it('sorts folders by name both ways in the table, folder tiles and tiles view, keeping jobs in order', async () => {
    useDevIntShape()
    const user = userEvent.setup()
    renderJobs()
    await screen.findByRole('group', { name: 'Folders' })
    expect(folderButtons()).toEqual(['Jobs in Dev, 8 jobs', 'Jobs in Int, 3 jobs'])
    await sortBy(user, 'Folder', 'Z to A')
    expect(folderButtons()).toEqual(['Jobs in Int, 3 jobs', 'Jobs in Dev, 8 jobs'])
    expect(tileNames()).toEqual(['Int', 'Dev'])
    expect(bar().getByRole('button', { name: /^Sort:/ })).toHaveTextContent('Folder, Z to A')
    await user.click(groupToggle('Dev'))
    expect(folderButtons().slice(2)).toEqual(['Jobs in VJ_VJE, 2 jobs', 'Jobs in TSL, 4 jobs', 'Jobs in Sig_Turn, 1 job'])
    await user.click(viewSwitch().querySelector('button:not([aria-pressed="true"])') as HTMLElement)
    expect(sectionNames()).toEqual(['Int', 'Dev', 'Dev / VJ_VJE', 'Dev / TSL', 'Dev / Sig_Turn'])
    expect(cardNames('Dev / TSL')).toEqual(['TSL job 1', 'TSL job 2', 'TSL job 3', 'TSL job 4'])
  })

  it('keeps the folders A to Z and sorts the jobs of each folder by another field', async () => {
    useDevIntShape()
    const user = userEvent.setup()
    const { location } = renderJobs(adminMe, '/jobs?view=tiles')
    await screen.findByRole('article', { name: 'Int job 1' })
    await sortBy(user, 'Job', 'Z to A')
    expect(sectionNames()).toEqual(['Dev', 'Dev / Sig_Turn', 'Dev / TSL', 'Dev / VJ_VJE', 'Int'])
    expect(cardNames('Dev / TSL')).toEqual(['TSL job 4', 'TSL job 3', 'TSL job 2', 'TSL job 1'])
    expect(location().search).toBe('?view=tiles&sort=job&dir=desc')
  })

  it('opens the folders when the sort is not by folder, and lets a person close one', async () => {
    useDevIntShape()
    const user = userEvent.setup()
    renderJobs()
    await screen.findByRole('group', { name: 'Folders' })
    await sortBy(user, 'Job')
    expect(groupToggle('Dev')).toHaveAttribute('aria-expanded', 'true')
    expect(groupToggle('TSL')).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getAllByRole('link', { name: /^TSL job / }).map((link) => link.textContent)).toEqual(['TSL job 1', 'TSL job 2', 'TSL job 3', 'TSL job 4'])
    await user.click(groupToggle('TSL'))
    expect(groupToggle('TSL')).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('link', { name: 'TSL job 1' })).not.toBeInTheDocument()
  })

  it('filters by a field, opens the folders holding a match and counts the matches', async () => {
    useDevIntShape()
    markProblems('TSL job 2')
    const user = userEvent.setup()
    const { location } = renderJobs()
    await screen.findByRole('group', { name: 'Folders' })
    await user.click(bar().getByRole('button', { name: 'Problems' }))
    await user.click(within(screen.getByRole('dialog', { name: 'Problems' })).getByRole('checkbox', { name: /^Has problems/ }))
    await user.keyboard('{Escape}')
    expect(groupToggle('Dev')).toHaveAttribute('aria-expanded', 'true')
    expect(groupToggle('TSL')).toHaveAttribute('aria-expanded', 'true')
    expect(folderButtons()).toEqual(['Jobs in Dev, 1 job', 'Jobs in TSL, 1 job'])
    expect(screen.getByRole('link', { name: 'TSL job 2' })).toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent('1 of 11 jobs')
    expect(location().search).toBe('?problems=yes')
    // The folder tiles are for getting around, so a filter takes none of them away.
    expect(tileNames()).toEqual(['Dev', 'Int'])
  })

  it('keeps the filters and sort when a folder is opened', async () => {
    useDevIntShape()
    const user = userEvent.setup()
    const { location } = renderJobs(adminMe, '/jobs?q=job&sort=job&dir=desc')
    await user.click(await screen.findByRole('button', { name: /^Dev,/ }))
    expect(location().search).toBe('?folder=Dev&q=job&sort=job&dir=desc')
    expect(bar().getByRole('status')).toHaveTextContent('8 jobs')
  })

  it('gives a section its own sort and filter that leave other sections alone, and Reset clears them', async () => {
    useDevIntShape()
    markProblems('TSL job 2', 'VJ job 1')
    const user = userEvent.setup()
    const { location } = renderJobs(adminMe, '/jobs?view=tiles')
    await screen.findByRole('article', { name: 'Int job 1' })

    await user.click(screen.getByRole('button', { name: 'Sort Dev / TSL: same as main' }))
    await user.click(screen.getByRole('radio', { name: 'Job' }))
    await user.click(screen.getByRole('button', { name: 'Z to A' }))
    await user.keyboard('{Escape}')
    expect(cardNames('Dev / TSL')).toEqual(['TSL job 4', 'TSL job 3', 'TSL job 2', 'TSL job 1'])
    expect(cardNames('Dev / VJ_VJE')).toEqual(['VJ job 1', 'VJ job 2'])

    await user.click(screen.getByRole('button', { name: 'Filter Dev / TSL' }))
    const menu = screen.getByRole('dialog', { name: 'Filter Dev / TSL' })
    await user.click(within(menu).getByRole('checkbox', { name: /^Has problems/ }))
    await user.keyboard('{Escape}')
    expect(cardNames('Dev / TSL')).toEqual(['TSL job 2'])
    expect(within(section('Dev / TSL')).getByText('1 of 4 jobs')).toBeInTheDocument()
    expect(cardNames('Dev / VJ_VJE')).toEqual(['VJ job 1', 'VJ job 2'])
    expect(location().search).toBe('?view=tiles')
    expect(bar().getByRole('status')).toHaveTextContent('8 of 11 jobs')

    await user.click(bar().getByRole('button', { name: 'Reset' }))
    expect(cardNames('Dev / TSL')).toEqual(['TSL job 1', 'TSL job 2', 'TSL job 3', 'TSL job 4'])
    expect(within(section('Dev / TSL')).queryByText(/of 4 jobs/)).not.toBeInTheDocument()
  })

  it('keeps a section whose own filter matches nothing, with a way to clear it', async () => {
    useDevIntShape()
    markProblems('TSL job 1')
    const user = userEvent.setup()
    renderJobs(adminMe, '/jobs?view=tiles')
    await screen.findByRole('article', { name: 'Int job 1' })
    await user.click(screen.getByRole('button', { name: 'Filter Dev / TSL' }))
    const menu = within(screen.getByRole('dialog', { name: 'Filter Dev / TSL' }))
    await user.click(menu.getByRole('checkbox', { name: /^Has problems/ }))
    // Only a job that ran in the last hour; the problem job here has not.
    await user.click(menu.getByRole('checkbox', { name: /^Last hour/ }))
    await user.keyboard('{Escape}')
    expect(within(section('Dev / TSL')).queryAllByRole('article')).toHaveLength(0)
    expect(within(section('Dev / TSL')).getByText(/No job in this folder matches/)).toBeInTheDocument()
    await user.click(within(section('Dev / TSL')).getByRole('button', { name: 'Clear the filter' }))
    expect(cardNames('Dev / TSL')).toHaveLength(4)
  })

  it('leaves the section controls out of an open folder that has no subfolders', async () => {
    useDevIntShape()
    renderJobs(adminMe, '/jobs?folder=Dev/TSL&view=tiles')
    await screen.findByRole('article', { name: 'TSL job 1' })
    expect(screen.queryByRole('button', { name: /^Filter TSL/ })).not.toBeInTheDocument()
    expect(bar().getByRole('status')).toHaveTextContent('4 jobs')
  })

  it('does not apply a section\'s own filter once its folder is opened and the controls are gone', async () => {
    useDevIntShape()
    markProblems('TSL job 2')
    const user = userEvent.setup()
    renderJobs(adminMe, '/jobs?view=tiles')
    await screen.findByRole('article', { name: 'Int job 1' })
    await user.click(screen.getByRole('button', { name: 'Filter Dev / TSL' }))
    await user.click(within(screen.getByRole('dialog', { name: 'Filter Dev / TSL' })).getByRole('checkbox', { name: /^Has problems/ }))
    await user.keyboard('{Escape}')
    await user.click(within(section('Dev / TSL')).getByRole('link', { name: 'Open folder' }))
    expect(screen.getAllByRole('article')).toHaveLength(4)
    expect(bar().getByRole('status')).toHaveTextContent('4 jobs')
    expect(bar().queryByRole('button', { name: 'Reset' })).not.toBeInTheDocument()
  })

  it('sorts from the column headers', async () => {
    useDevIntShape()
    const user = userEvent.setup()
    renderJobs()
    await openAllGroups()
    await user.click(screen.getByRole('button', { name: 'Job' }))
    expect(screen.getByRole('columnheader', { name: 'Job' })).toHaveAttribute('aria-sort', 'ascending')
    expect(screen.getAllByRole('link', { name: /^Int job / }).map((link) => link.textContent)).toEqual(['Int job 1', 'Int job 2', 'Int job 3'])
  })
})
