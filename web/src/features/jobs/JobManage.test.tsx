import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Route, Routes } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import { failNext, jobManagerMe, mockState, requests, viewerMe } from '../../test/server'
import { renderApp } from '../../test/render'
import { JobPage } from './JobPage'

function renderJob(me = jobManagerMe) {
  return renderApp(
    <Routes>
      <Route path="/jobs" element={<p>Jobs list</p>} />
      <Route path="/jobs/:id" element={<JobPage />} />
    </Routes>,
    { route: '/jobs/deploy-backend', me },
  )
}

const sent = (method: string) => requests.filter((request) => request.method === method && request.path.startsWith('/api/v1/jobs/'))
const field = (name: string) => screen.getByRole('textbox', { name })

async function openEdit(user = userEvent.setup()) {
  await user.click(await screen.findByRole('button', { name: 'Edit source' }))
  return user
}

/** Ends every run of the fixture job, so nothing blocks deleting it. */
function endRunsOfBackend() {
  for (const run of mockState().runs) {
    if (run.job_source_id === 1) run.state = 'succeeded'
  }
}

describe('managing a job from its page', () => {
  it('offers Edit source and Delete job only to someone who may manage the job', async () => {
    const first = renderJob(viewerMe)
    await screen.findByRole('heading', { level: 1, name: 'Backend and microservices' })
    expect(screen.queryByRole('button', { name: 'Edit source' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Delete job' })).not.toBeInTheDocument()
    first.unmount()
    renderJob()
    expect(await screen.findByRole('button', { name: 'Edit source' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Delete job' })).toBeInTheDocument()
  })

  it('opens the edit form with the job\'s repository, branch and path, and saves a new path', async () => {
    renderJob()
    const user = await openEdit()
    expect(field('Repository')).toHaveValue('example-org/deploy-jobs')
    expect(field('Branch')).toHaveValue('main')
    expect(field('Path to the job YAML')).toHaveValue('jobs/deploy-backend.yaml')
    await user.clear(field('Path to the job YAML'))
    await user.type(field('Path to the job YAML'), 'moved/deploy-backend.yaml')
    await user.click(screen.getByRole('button', { name: 'Read YAML and save' }))
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Read YAML and save' })).not.toBeInTheDocument())
    expect(sent('PUT')[0]!.body).toEqual({ repo: 'example-org/deploy-jobs', branch: 'main', path: 'moved/deploy-backend.yaml' })
    expect(mockState().jobs[0]).toMatchObject({ job_id: 'deploy-backend', path: 'moved/deploy-backend.yaml' })
  })

  it('follows the job to its new address when the new file names another job id', async () => {
    const { location } = renderJob()
    const user = await openEdit()
    await user.clear(field('Path to the job YAML'))
    await user.type(field('Path to the job YAML'), 'jobs/renamed-backend.yaml')
    await user.click(screen.getByRole('button', { name: 'Read YAML and save' }))
    await waitFor(() => expect(location().pathname).toBe('/jobs/renamed-backend'))
    expect(await screen.findByRole('heading', { level: 1, name: 'Backend and microservices' })).toBeInTheDocument()
  })

  it('shows why a file is refused and keeps what was typed', async () => {
    renderJob()
    const user = await openEdit()
    await user.clear(field('Path to the job YAML'))
    await user.type(field('Path to the job YAML'), 'jobs/broken.yaml')
    await user.click(screen.getByRole('button', { name: 'Read YAML and save' }))
    expect(await screen.findByText(/must be a readable job file with a valid job id/)).toBeInTheDocument()
    expect(screen.getByText(/missing required field "job"/)).toBeInTheDocument()
    expect(field('Path to the job YAML')).toHaveValue('jobs/broken.yaml')
    expect(mockState().jobs[0]!.path).toBe('jobs/deploy-backend.yaml')
  })

  it('closes the edit form without a request on Cancel', async () => {
    renderJob()
    const user = await openEdit()
    await user.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('textbox', { name: 'Repository' })).not.toBeInTheDocument()
    expect(sent('PUT')).toHaveLength(0)
  })

  it('deletes the job after a confirmation that says what goes with it, and returns to Jobs', async () => {
    endRunsOfBackend()
    const user = userEvent.setup()
    renderJob()
    await user.click(await screen.findByRole('button', { name: 'Delete job' }))
    const dialog = screen.getByRole('dialog', { name: 'Delete Backend and microservices?' })
    expect(dialog).toHaveTextContent(/every run of it/)
    expect(dialog).toHaveTextContent(/cannot be undone/)
    expect(sent('DELETE')).toHaveLength(0)
    await user.click(within(dialog).getByRole('button', { name: 'Delete job' }))
    expect(await screen.findByText('Jobs list')).toBeInTheDocument()
    expect(sent('DELETE').map((request) => request.path)).toEqual(['/api/v1/jobs/deploy-backend'])
    expect(mockState().jobs.some((job) => job.job_id === 'deploy-backend')).toBe(false)
    expect(mockState().runs.some((run) => run.job_source_id === 1)).toBe(false)
  })

  it('keeps the job when the confirmation is dismissed', async () => {
    const user = userEvent.setup()
    renderJob()
    await user.click(await screen.findByRole('button', { name: 'Delete job' }))
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Go back' }))
    expect(sent('DELETE')).toHaveLength(0)
    expect(screen.getByRole('heading', { level: 1, name: 'Backend and microservices' })).toBeInTheDocument()
  })

  it('says why the server refuses a delete and stays on the job', async () => {
    const user = userEvent.setup()
    renderJob()
    failNext('DELETE', '/api/v1/jobs/deploy-backend', 409, 'conflict', 'the job has a run that has not ended: wait for it or cancel it, then delete the job')
    await user.click(await screen.findByRole('button', { name: 'Delete job' }))
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Delete job' }))
    expect(await screen.findByText(/has a run that has not ended/)).toBeInTheDocument()
    expect(screen.getByRole('heading', { level: 1, name: 'Backend and microservices' })).toBeInTheDocument()
  })
})
