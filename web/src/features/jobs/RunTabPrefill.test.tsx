import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it } from 'vitest'
import { http, HttpResponse } from 'msw'
import { Navigate, Route, Routes, useNavigate } from 'react-router-dom'
import { adminMe, mockState, server } from '../../test/server'
import { renderApp } from '../../test/render'
import { chooseOption, selectedValue } from '../../test/select'
import type { JobInput } from '../../api/types'
import { JobPage } from './JobPage'
import { RUN_PREFILL_STATE, type RunPrefill } from './runPrefill'

const inputs: JobInput[] = [
  { name: 'workers', type: 'integer', title: 'Number of workers', default: '4', min: 0, max: 20 },
  { name: 'reason', type: 'text', title: 'Why', max_length: 200 },
]

const prefill: RunPrefill = {
  text: 'deploy backend 1.9.4 with 6 workers',
  inputs: { workers: '6', reason: 'peak load' },
  selection: [{ group: 'backends', version: '1.9.4', services: [] }],
  unresolved: [],
}

// The palette hands the form its values in the router's location state, so the test arrives at the Run tab with a navigation.
function renderWithPrefill(state: RunPrefill | null, search = '&env=hetzner-02') {
  const target = `/jobs/deploy-backend?tab=run${search}`
  return renderApp(
    <Routes>
      <Route
        path="/start"
        element={<Navigate to={target} replace state={state === null ? undefined : { [RUN_PREFILL_STATE]: state }} />}
      />
      <Route path="/jobs/:id" element={<JobPage />} />
      <Route path="/runs/:id" element={<p>Run page</p>} />
    </Routes>,
    { route: '/start', me: adminMe },
  )
}

// A second palette fill while the same Run tab is open: the same route, new state.
function FillAgain({ state }: { state: RunPrefill }) {
  const navigate = useNavigate()
  return (
    <button type="button" onClick={() => void navigate('/jobs/deploy-backend?tab=run&env=hetzner-02', { state: { [RUN_PREFILL_STATE]: state } })}>
      Fill again
    </button>
  )
}

const runButton = () => screen.findByRole('button', { name: 'Run' })
const backendVersion = async () => screen.findByRole('combobox', { name: 'Backend services version' })

beforeEach(() => {
  mockState().jobs.find((job) => job.id === 1)!.definition!.inputs = inputs
})

describe('the Run tab started from the palette', () => {
  it('fills a text input and an integer input from the prefill', async () => {
    renderWithPrefill(prefill)
    expect(await screen.findByRole('spinbutton', { name: 'Number of workers' })).toHaveValue(6)
    expect(screen.getByRole('textbox', { name: 'Why' })).toHaveValue('peak load')
  })

  it('selects the prefilled version when the environment offers it', async () => {
    renderWithPrefill(prefill)
    expect(selectedValue(await backendVersion())).toBe('1.9.4')
  })

  it('shows the banner with the words, and the lines that were not filled in', async () => {
    renderWithPrefill({ ...prefill, unresolved: [{ field: 'reason', value: 'later', reason: 'not a known input' }] })
    expect(await screen.findByText('Filled in from "deploy backend 1.9.4 with 6 workers". Check everything, then press Run.')).toBeInTheDocument()
    expect(screen.getByText('Not filled in:')).toBeInTheDocument()
    expect(screen.getByText('reason: later — not a known input')).toBeInTheDocument()
  })

  it('names a prefilled version the environment does not offer, and cannot run it', async () => {
    renderWithPrefill({ ...prefill, selection: [{ group: 'backends', version: '9.9.9', services: [] }] })
    expect(await screen.findByText('Version 9.9.9 of Backend services is not available in hetzner-02.')).toBeInTheDocument()
    expect(await runButton()).toBeDisabled()
  })

  it('never creates a run by itself; the press on Run starts it with the prefilled inputs', async () => {
    const posts: unknown[] = []
    server.use(
      http.post('/api/v1/jobs/deploy-backend/runs', async ({ request }) => {
        posts.push(await request.json())
        return HttpResponse.json({ id: 110 })
      }),
    )
    renderWithPrefill(prefill)
    await backendVersion()
    await waitFor(() => expect(screen.getByRole('button', { name: 'Run' })).toBeEnabled())
    expect(posts).toHaveLength(0)
    await userEvent.click(screen.getByRole('button', { name: 'Run' }))
    await waitFor(() => expect(posts).toHaveLength(1))
    expect(posts[0]).toEqual({
      environment: 'hetzner-02',
      selection: { backends: { version: '1.9.4', services: { 'backend-api': '1.9.4' } } },
      inputs: { workers: 6, reason: 'peak load' },
      start: true,
    })
  })

  it('takes the values of a second fill while the Run tab is already open', async () => {
    const second: RunPrefill = { ...prefill, text: 'deploy backend with 9 workers', inputs: { workers: '9' } }
    renderApp(
      <Routes>
        <Route
          path="/start"
          element={<Navigate to="/jobs/deploy-backend?tab=run&env=hetzner-02" replace state={{ [RUN_PREFILL_STATE]: prefill }} />}
        />
        <Route path="/jobs/:id" element={<><JobPage /><FillAgain state={second} /></>} />
      </Routes>,
      { route: '/start', me: adminMe },
    )
    expect(await screen.findByRole('spinbutton', { name: 'Number of workers' })).toHaveValue(6)
    await userEvent.click(screen.getByRole('button', { name: 'Fill again' }))
    await waitFor(() => expect(screen.getByRole('spinbutton', { name: 'Number of workers' })).toHaveValue(9))
    expect(screen.getByText('Filled in from "deploy backend with 9 workers". Check everything, then press Run.')).toBeInTheDocument()
  })

  it('keeps the filled values and the banner when the person changes the environment', async () => {
    renderWithPrefill(prefill)
    expect(await screen.findByRole('spinbutton', { name: 'Number of workers' })).toHaveValue(6)
    await chooseOption(userEvent, await screen.findByRole('combobox', { name: 'Environment' }), 'hetzner-03 (dev)')
    await waitFor(() => expect(selectedValue(screen.getByRole('combobox', { name: 'Environment' }))).toBe('hetzner-03'))
    expect(screen.getByRole('spinbutton', { name: 'Number of workers' })).toHaveValue(6)
    expect(screen.getByText('Filled in from "deploy backend 1.9.4 with 6 workers". Check everything, then press Run.')).toBeInTheDocument()
  })

  it('without a prefill, the form is the default form with no banner', async () => {
    renderWithPrefill(null)
    expect(await screen.findByRole('spinbutton', { name: 'Number of workers' })).toHaveValue(4)
    expect(screen.getByRole('textbox', { name: 'Why' })).toHaveValue('')
    expect(selectedValue(await backendVersion())).toBe('')
    expect(screen.queryByText(/Filled in from/)).not.toBeInTheDocument()
    expect(screen.queryByText('Not filled in:')).not.toBeInTheDocument()
  })
})
