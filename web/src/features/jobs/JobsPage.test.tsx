import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { Route, Routes } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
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
const jobRowOf = (title: string) => screen.getByRole('link', { name: title }).closest('tr') as HTMLElement

describe('JobsPage', () => {
  it('groups jobs under their folders with counts and a count line', async () => {
    renderJobs()
    expect(await screen.findByRole('link', { name: 'Backend and microservices' })).toBeInTheDocument()
    expect(screen.getByText(/4 jobs in 3 folders/)).toBeInTheDocument()
    expect(groupRow('Backend')).toHaveTextContent('2 jobs')
    expect(groupRow('Portal')).toHaveTextContent('1 job')
    expect(groupRow('Releases')).toHaveTextContent('1 job')
    const backend = groupRow('Backend')
    expect(backend.nextElementSibling).toHaveTextContent('Backend and microservices')
    expect(within(jobRowOf('Backend and microservices')).getByText('deploy-backend')).toBeInTheDocument()
  })

  it('has no State column', async () => {
    renderJobs()
    await screen.findByRole('link', { name: 'Portal services' })
    expect(screen.queryByRole('columnheader', { name: 'State' })).not.toBeInTheDocument()
  })

  it('links each job to its page', async () => {
    renderJobs()
    expect(await screen.findByRole('link', { name: 'Portal services' })).toHaveAttribute('href', '/jobs/3')
  })

  it('shows deploys, approval, state and last run for each job', async () => {
    renderJobs()
    await screen.findByRole('link', { name: 'Portal services' })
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
    await screen.findByRole('link', { name: 'Portal services' })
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
    const link = await screen.findByRole('link', { name: 'release/yumdrake.yaml' })
    expect(await within(link.closest('tr') as HTMLElement).findByText('No runs yet')).toBeInTheDocument()
  })

  it('says "No recent runs" for a job that has none in the newest runs, when older runs exist', async () => {
    const template = mockState().runs.find((run) => run.id === 109)!
    for (let index = 0; index < 100; index += 1) {
      mockState().runs.push({ ...template, id: 400 + index })
    }
    renderJobs()
    await screen.findByRole('link', { name: 'Portal services' })
    expect(await within(jobRowOf('Portal services')).findByText('No recent runs')).toBeInTheDocument()
    expect(within(jobRowOf('Backend and microservices')).getByText('Succeeded')).toBeInTheDocument()
  })

  it('still lists the jobs when the runs cannot be loaded', async () => {
    failNext('GET', '/api/v1/runs', 500, 'internal')
    renderJobs()
    expect(await screen.findByRole('link', { name: 'Portal services' })).toBeInTheDocument()
    await waitFor(() => expect(within(jobRowOf('Portal services')).getByText('Not available')).toBeInTheDocument())
  })

  it('says a job that was never read cannot run, deploys no services and needs no approval', async () => {
    renderJobs()
    const link = await screen.findByRole('link', { name: 'release/yumdrake.yaml' })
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
    const row = within(await screen.findByRole('link', { name: 'Backend and microservices' }).then((a) => a.closest('tr') as HTMLElement))
    expect(row.getByText('None')).toBeInTheDocument()
  })

  it('narrows by title and by id when searching', async () => {
    const user = userEvent.setup()
    renderJobs()
    await screen.findByRole('link', { name: 'Portal services' })
    await user.type(screen.getByRole('searchbox', { name: 'Find a job' }), 'billing')
    expect(screen.getByRole('link', { name: 'Billing service only' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Portal services' })).not.toBeInTheDocument()
    expect(groupRows().map((row) => row.textContent)).toEqual([expect.stringMatching(/^Backend/)])
    await user.clear(screen.getByRole('searchbox', { name: 'Find a job' }))
    await user.type(screen.getByRole('searchbox', { name: 'Find a job' }), 'deploy-portal')
    expect(screen.getByRole('link', { name: 'Portal services' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Billing service only' })).not.toBeInTheDocument()
  })

  it('says no job matches a search and what to do', async () => {
    const user = userEvent.setup()
    renderJobs()
    await screen.findByRole('link', { name: 'Portal services' })
    await user.type(screen.getByRole('searchbox', { name: 'Find a job' }), 'zzz')
    expect(screen.getByText('No job matches your search')).toBeInTheDocument()
    expect(screen.getByText(/Clear the search/)).toBeInTheDocument()
  })

  it('shows a big tile per folder with its name and job count', async () => {
    renderJobs()
    await screen.findByRole('link', { name: 'Portal services' })
    expect(tile('Backend')).toHaveTextContent('2 jobs')
    expect(tile('Portal')).toHaveTextContent('1 job')
    expect(tile('Releases')).toHaveTextContent('1 job')
    expect(screen.queryByRole('combobox', { name: 'Folder' })).not.toBeInTheDocument()
    expect(headline()).toHaveTextContent(/^Jobs$/)
  })

  it('opens a folder from its tile: the address, the table and the headline follow', async () => {
    const user = userEvent.setup()
    const { location } = renderJobs()
    await screen.findByRole('link', { name: 'Portal services' })
    await user.click(tile('Portal'))
    expect(location().search).toBe('?folder=2')
    expect(tile('Portal')).toHaveAttribute('aria-current', 'true')
    expect(headline()).toHaveTextContent('Jobs / Portal')
    expect(screen.getByRole('link', { name: 'Portal services' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Billing service only' })).not.toBeInTheDocument()
    expect(groupRows()).toHaveLength(0)
  })

  it('goes back to all jobs from the Jobs link in the headline', async () => {
    const user = userEvent.setup()
    const { location } = renderJobs(adminMe, '/jobs?folder=2')
    await screen.findByRole('link', { name: 'Portal services' })
    await user.click(within(headline()).getByRole('link', { name: 'Jobs' }))
    expect(location().search).toBe('')
    expect(screen.getByRole('link', { name: 'Billing service only' })).toBeInTheDocument()
    expect(groupRows()).toHaveLength(3)
  })

  it('searches within the open folder', async () => {
    const user = userEvent.setup()
    renderJobs(adminMe, '/jobs?folder=1')
    await screen.findByRole('link', { name: 'Billing service only' })
    await user.type(screen.getByRole('searchbox', { name: 'Find a job' }), 'portal')
    expect(screen.getByText('No job matches your search')).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Portal services' })).not.toBeInTheDocument()
  })

  it('says an empty folder has no jobs yet', async () => {
    const user = userEvent.setup()
    mockState().jobs = mockState().jobs.filter((job) => job.folder_id !== 3)
    renderJobs()
    await screen.findByRole('link', { name: 'Portal services' })
    expect(screen.getByText('No jobs in this folder yet')).toBeInTheDocument()
    await user.click(tile('Releases'))
    expect(screen.getByText('No jobs in this folder yet')).toBeInTheDocument()
    expect(screen.queryByText('No job matches your search')).not.toBeInTheDocument()
  })

  it('offers the open folder as the default for a new job', async () => {
    const user = userEvent.setup()
    renderJobs(adminMe, '/jobs?folder=2')
    await screen.findByRole('link', { name: 'Portal services' })
    await user.click(screen.getByRole('button', { name: 'Add job' }))
    expect(screen.getByRole('combobox', { name: 'Folder for the new job' })).toHaveDisplayValue('Portal')
  })

  it('shows no buttons and no folder selects, and requests nothing it may not, without manage_jobs', async () => {
    renderJobs(viewerMe)
    await screen.findByRole('link', { name: 'Portal services' })
    expect(screen.queryByRole('button', { name: 'Add job' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'New folder' })).not.toBeInTheDocument()
    expect(screen.queryByRole('combobox', { name: /Folder for/ })).not.toBeInTheDocument()
    expect(requests.filter((request) => request.method !== 'GET')).toEqual([])
    expect(requests.filter((request) => request.status === 403)).toEqual([])
  })

  it('shows the buttons and a folder select per job with manage_jobs', async () => {
    renderJobs(jobManagerMe)
    await screen.findByRole('link', { name: 'Portal services' })
    expect(screen.getByRole('button', { name: 'Add job' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'New folder' })).toBeInTheDocument()
    expect(screen.getAllByRole('combobox', { name: /Folder for/ })).toHaveLength(4)
  })

  it('adds a job and opens its page', async () => {
    const user = userEvent.setup()
    const { location } = renderJobs()
    await screen.findByRole('link', { name: 'Portal services' })
    await user.click(screen.getByRole('button', { name: 'Add job' }))
    await user.selectOptions(screen.getByRole('combobox', { name: 'Folder for the new job' }), 'Portal')
    await user.type(screen.getByRole('textbox', { name: 'Repository' }), 'example-org/search')
    await user.clear(screen.getByRole('textbox', { name: 'Branch' }))
    await user.type(screen.getByRole('textbox', { name: 'Branch' }), 'main')
    await user.type(screen.getByRole('textbox', { name: 'Path to the job YAML' }), 'deploy/search.yaml')
    await user.click(screen.getByRole('button', { name: 'Read YAML and add job' }))
    expect(await screen.findByText('Job page opened')).toBeInTheDocument()
    const created = mockState().jobs.at(-1)
    expect(created).toMatchObject({ repo: 'example-org/search', branch: 'main', path: 'deploy/search.yaml', folder: 'Portal' })
    expect(location().pathname).toBe(`/jobs/${created?.id}`)
  })

  it('says a file that is already a job is registered, and keeps what was typed', async () => {
    const user = userEvent.setup()
    renderJobs()
    await screen.findByRole('link', { name: 'Portal services' })
    await user.click(screen.getByRole('button', { name: 'Add job' }))
    await user.type(screen.getByRole('textbox', { name: 'Repository' }), 'example-org/deploy-jobs')
    await user.type(screen.getByRole('textbox', { name: 'Path to the job YAML' }), 'jobs/deploy-backend.yaml')
    await user.click(screen.getByRole('button', { name: 'Read YAML and add job' }))
    expect(await screen.findByText('This file is already registered as a job')).toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: 'Repository' })).toHaveValue('example-org/deploy-jobs')
  })

  it('shows a field error on its field', async () => {
    const user = userEvent.setup()
    renderJobs()
    await screen.findByRole('link', { name: 'Portal services' })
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
    await screen.findByRole('link', { name: 'Portal services' })
    await user.click(screen.getByRole('button', { name: 'Add job' }))
    await user.type(screen.getByRole('textbox', { name: 'Repository' }), 'example-org/search')
    await user.type(screen.getByRole('textbox', { name: 'Path to the job YAML' }), 'deploy/search.yaml')
    failNext('POST', '/api/v1/jobs', 403, 'forbidden', 'You do not have permission to do this')
    await user.click(screen.getByRole('button', { name: 'Read YAML and add job' }))
    expect(await screen.findByText('You do not have permission to do this')).toBeInTheDocument()
  })

  it('creates a folder, shows it at once and selects it in the filter', async () => {
    const user = userEvent.setup()
    renderJobs()
    await screen.findByRole('link', { name: 'Portal services' })
    await user.click(screen.getByRole('button', { name: 'New folder' }))
    await user.type(screen.getByRole('textbox', { name: 'Folder name' }), 'Search')
    await user.click(screen.getByRole('button', { name: 'Create folder' }))
    await waitFor(() => expect(tile('Search')).toHaveAttribute('aria-current', 'true'))
    expect(screen.getByText('No jobs in this folder yet')).toBeInTheDocument()
    expect(screen.queryByRole('textbox', { name: 'Folder name' })).not.toBeInTheDocument()
    expect(mockState().folders.map((folder) => folder.name)).toContain('Search')
  })

  it('shows a refused folder name next to the field', async () => {
    const user = userEvent.setup()
    renderJobs()
    await screen.findByRole('link', { name: 'Portal services' })
    await user.click(screen.getByRole('button', { name: 'New folder' }))
    await user.type(screen.getByRole('textbox', { name: 'Folder name' }), 'Backend')
    await user.click(screen.getByRole('button', { name: 'Create folder' }))
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: 'Folder name' })).toHaveValue('Backend')
  })

  it('moves a job at once and keeps it there when the server agrees', async () => {
    const user = userEvent.setup()
    renderJobs()
    await screen.findByRole('link', { name: 'Portal services' })
    delayNext('PATCH', '/api/v1/jobs/3', 200)
    await user.selectOptions(within(jobRowOf('Portal services')).getByRole('combobox', { name: /Folder for/ }), 'Releases')
    expect(groupRow('Releases')).toHaveTextContent('2 jobs')
    await waitFor(() => expect(mockState().jobs.find((job) => job.id === 3)?.folder).toBe('Releases'))
    expect(groupRow('Releases')).toHaveTextContent('2 jobs')
  })

  it('puts the job back with a message next to it when the server refuses the move', async () => {
    const user = userEvent.setup()
    renderJobs()
    await screen.findByRole('link', { name: 'Portal services' })
    failNext('PATCH', '/api/v1/jobs/3', 403, 'forbidden', 'You do not have permission to do this')
    await user.selectOptions(within(jobRowOf('Portal services')).getByRole('combobox', { name: /Folder for/ }), 'Releases')
    const row = within(jobRowOf('Portal services'))
    expect(await row.findByText(/could not move/i)).toBeInTheDocument()
    expect(row.getByText(/You do not have permission to do this/)).toBeInTheDocument()
    expect(row.getByRole('combobox', { name: /Folder for/ })).toHaveDisplayValue('Portal')
    expect(groupRow('Portal')).toHaveTextContent('1 job')
    expect(groupRow('Releases')).toHaveTextContent('1 job')
  })

  it('shows a loading state, then the jobs', async () => {
    delayNext('GET', '/api/v1/jobs', 100)
    renderJobs()
    expect(await screen.findByText('Loading')).toBeInTheDocument()
    expect(await screen.findByRole('link', { name: 'Portal services' })).toBeInTheDocument()
  })

  it('shows a readable error with a retry when the list cannot be loaded', async () => {
    const user = userEvent.setup()
    failNext('GET', '/api/v1/jobs', 500, 'internal', 'The database is down')
    renderJobs()
    expect(await screen.findByRole('alert')).toHaveTextContent('The database is down')
    await user.click(screen.getByRole('button', { name: 'Try again' }))
    expect(await screen.findByRole('link', { name: 'Portal services' })).toBeInTheDocument()
  })

  it('tells a person with nothing yet what to do', async () => {
    mockState().jobs = []
    mockState().folders = []
    renderJobs()
    expect(await screen.findByText('No jobs yet')).toBeInTheDocument()
    expect(screen.getByText(/Create a folder, then add a job/)).toBeInTheDocument()
  })
})
