import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { http, HttpResponse } from 'msw'
import { Route, Routes } from 'react-router-dom'
import { adminMe, requests, server } from '../../test/server'
import { renderApp } from '../../test/render'
import { JobPage } from './JobPage'
import { chooseOption } from '../../test/select'

const created = () => requests.filter((request) => request.method === 'POST' && /^\/api\/v1\/jobs\/[^/]+\/runs$/.test(request.path))
const image = (tag: string) => ({ tag, digest: `sha256:${tag}`, pushed_at: '2026-11-26T12:00:00Z' })

// Job 3 deploys backend-api and billing as one group, "Portal services".
function arrange(configBranches: object = { groups: [{ group: 'portal', repos: [{ repo: 'example-org/env-config-repo', branches: ['dev', 'hotfix/env', 'v1.9.4'], unavailable: '' }] }] }) {
  server.use(
    http.get('/api/v1/jobs/deploy-portal/versions', () =>
      HttpResponse.json({
        groups: { portal: { common: ['1.9.4', '1.9.3'], services: { 'backend-api': ['1.9.4', '1.9.3'].map(image), billing: ['1.9.4', '1.9.3'].map(image) }, unavailable: {} } },
      }),
    ),
    http.get('/api/v1/jobs/deploy-portal/config-branches', () => HttpResponse.json(configBranches)),
  )
  return renderApp(
    <Routes>
      <Route path="/jobs/:id" element={<JobPage />} />
      <Route path="/runs/:id" element={<p>Run page</p>} />
    </Routes>,
    { route: '/jobs/deploy-portal?tab=run', me: adminMe },
  )
}

const branchInput = () => screen.findByRole('combobox', { name: 'Portal services env config branch' })

describe('the env config branch on the Run tab', () => {
  it('defaults to the version and sends no config_branch', async () => {
    arrange()
    const input = await branchInput()
    expect(input).toHaveValue('')
    await chooseOption(userEvent, await screen.findByRole('combobox', { name: 'Portal services version' }), '1.9.4')
    expect(input).toHaveAttribute('placeholder', 'Same as version (1.9.4)')
    await userEvent.click(screen.getByRole('button', { name: 'Run' }))
    await waitFor(() => expect(created()).toHaveLength(1))
    expect(created()[0]!.body).toEqual({
      environment: 'hetzner-01',
      selection: { portal: { version: '1.9.4', services: { 'backend-api': '1.9.4', billing: '1.9.4' } } },
      start: true,
    })
  })

  it('offers the repository branches and sends the chosen one, which survives a version change', async () => {
    arrange()
    const input = await branchInput()
    const suggestions = Array.from(document.querySelectorAll(`datalist#${CSS.escape(input.getAttribute('list') ?? '')} option`)).map((option) => option.getAttribute('value'))
    expect(suggestions).toEqual(['dev', 'hotfix/env', 'v1.9.4'])
    await userEvent.type(input, 'hotfix/env')
    await chooseOption(userEvent, await screen.findByRole('combobox', { name: 'Portal services version' }), '1.9.4')
    await chooseOption(userEvent, screen.getByRole('combobox', { name: 'Portal services version' }), '1.9.3')
    expect(input).toHaveValue('hotfix/env')
    expect(screen.getByText(/config branch hotfix\/env/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Run' }))
    await waitFor(() => expect(created()).toHaveLength(1))
    expect(created()[0]!.body).toEqual({
      environment: 'hetzner-01',
      selection: { portal: { version: '1.9.3', config_branch: 'hotfix/env', services: { 'backend-api': '1.9.3', billing: '1.9.3' } } },
      start: true,
    })
  })

  it('says why a repository could not be listed and still lets a branch be typed', async () => {
    arrange({ groups: [{ group: 'portal', repos: [{ repo: 'example-org/env-config-repo', branches: [], unavailable: 'GitHub rate limit reached' }] }] })
    await userEvent.type(await branchInput(), 'release')
    expect(screen.getByText(/example-org\/env-config-repo: GitHub rate limit reached/)).toBeInTheDocument()
  })

  it('keeps a typed branch visible and clearable after the branch list is lost', async () => {
    arrange()
    server.use(
      http.get('/api/v1/jobs/deploy-portal/config-branches', ({ request }) =>
        new URL(request.url).searchParams.get('environment') === 'hetzner-02'
          ? HttpResponse.json({ error: 'boom' }, { status: 500 })
          : HttpResponse.json({ groups: [{ group: 'portal', repos: [{ repo: 'example-org/env-config-repo', branches: ['dev'], unavailable: '' }] }] }),
      ),
    )
    await userEvent.type(await branchInput(), 'hotfix/env')
    await chooseOption(userEvent, await screen.findByRole('combobox', { name: 'Environment' }), 'hetzner-02')
    await chooseOption(userEvent, await screen.findByRole('combobox', { name: 'Portal services version' }), '1.9.4')
    const input = await branchInput()
    expect(input).toHaveValue('hotfix/env')
    await userEvent.clear(input)
    await userEvent.click(screen.getByRole('button', { name: 'Run' }))
    await waitFor(() => expect(created()).toHaveLength(1))
    expect(created()[0]!.body).toMatchObject({ environment: 'hetzner-02' })
    expect(JSON.stringify(created()[0]!.body)).not.toContain('config_branch')
  })

  it('ties the repository problem to the input', async () => {
    arrange({ groups: [{ group: 'portal', repos: [{ repo: 'example-org/env-config-repo', branches: [], unavailable: 'GitHub rate limit reached' }] }] })
    const input = await branchInput()
    const describing = (input.getAttribute('aria-describedby') ?? '').split(' ').map((id) => document.getElementById(id)?.textContent)
    expect(describing.some((text) => text?.includes('GitHub rate limit reached'))).toBe(true)
  })

  it('shows no control for a group without env files', async () => {
    arrange({ groups: [] })
    await screen.findByRole('combobox', { name: 'Portal services version' })
    expect(screen.queryByRole('combobox', { name: 'Portal services env config branch' })).not.toBeInTheDocument()
  })
})
