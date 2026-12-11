import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { http, HttpResponse } from 'msw'
import { Route, Routes } from 'react-router-dom'
import { adminMe, delayNext, failNext, mockState, qaMe, requests, server, viewerMe } from '../../test/server'
import { renderApp } from '../../test/render'
import { JobPage } from './JobPage'
import { chooseOption, optionLabels, selectedValue } from '../../test/select'
import { CARD_HEADER } from '../assistant/cardModel'

const jobAddressOf: Record<number, string> = { 1: 'deploy-backend', 2: 'deploy-billing', 3: 'deploy-portal', 4: 'release-platform' }

function renderRunTab(jobId: number, search = '', me = adminMe) {
  return renderApp(
    <Routes>
      <Route path="/jobs/:id" element={<JobPage />} />
      <Route path="/runs/:id" element={<p>Run page</p>} />
    </Routes>,
    { route: `/jobs/${jobAddressOf[jobId]}?tab=run${search}`, me },
  )
}

const planButton = () => screen.findByRole('button', { name: 'Run' })
const environmentSelect = () => screen.findByRole('combobox', { name: 'Environment' })
const created = () => requests.filter((request) => request.method === 'POST' && /^\/api\/v1\/jobs\/[^/]+\/runs$/.test(request.path))

// Job 3 deploys backend-api and billing as one group, "Portal services". The mock's two services share no tag,
// so these tests arrange versions with a common tag.
function portalVersions(hold?: Promise<void>) {
  const image = (tag: string) => ({ tag, digest: `sha256:${tag}`, pushed_at: '2026-11-26T12:00:00Z' })
  server.use(
    http.get('/api/v1/jobs/deploy-portal/versions', async ({ request }) => {
      const environment = new URL(request.url).searchParams.get('environment')
      if (hold && environment === 'hetzner-02') await hold
      const backend = ['1.9.4', '1.9.3', '1.9.2'].map(image)
      if (environment === 'hetzner-03') {
        return HttpResponse.json({
          groups: { portal: { common: ['1.9.4', '1.9.3', '1.9.2'], services: { 'backend-api': backend }, unavailable: { billing: 'not in this environment' } } },
        })
      }
      return HttpResponse.json({
        groups: { portal: { common: ['1.9.4', '1.9.3'], services: { 'backend-api': backend, billing: ['2.4.0', '1.9.4', '1.9.3'].map(image) }, unavailable: {} } },
      })
    }),
  )
}

const portalGroup = () => screen.findByRole('checkbox', { name: /Portal services/ })
// No version is chosen for the person: a test that plans a run picks one first.
const pickBackend = async () => chooseOption(userEvent, await screen.findByRole('combobox', { name: 'Backend services version' }), '1.9.4')
const pickVersion = (group: string, tag: string) => chooseOption(userEvent, screen.getByRole('combobox', { name: `${group} version` }), tag)

describe('the assistant card on the Run tab', () => {
  // Records the card header of each run the Run tab starts on the backend job.
  function recordStarts(): (string | null)[] {
    const headers: (string | null)[] = []
    server.use(
      http.post('/api/v1/jobs/deploy-backend/runs', ({ request }) => {
        headers.push(request.headers.get(CARD_HEADER))
        return HttpResponse.json({ id: 110 })
      }),
    )
    return headers
  }

  it('a card in the URL preselects the environment and sends the card header', async () => {
    const headers = recordStarts()
    renderRunTab(1, '&env=hetzner-02&assistant_card=card-7')
    expect(selectedValue(await environmentSelect())).toBe('hetzner-02')
    await pickBackend()
    await userEvent.click(await planButton())
    await waitFor(() => expect(headers).toEqual(['card-7']))
  })

  it('choosing another environment than the card proposed drops the card, so the run is not labelled via the assistant', async () => {
    const headers = recordStarts()
    const { location } = renderRunTab(1, '&env=hetzner-02&assistant_card=card-7')
    expect(selectedValue(await environmentSelect())).toBe('hetzner-02')
    await chooseOption(userEvent, await environmentSelect(), 'hetzner-03 (dev)')
    await waitFor(() => expect(location().search).not.toContain('assistant_card'))
    expect(location().search).toContain('env=hetzner-03')
    await pickBackend()
    await userEvent.click(await planButton())
    await waitFor(() => expect(headers).toEqual([null]))
  })

  it('no card, no header', async () => {
    const headers = recordStarts()
    renderRunTab(1)
    await pickBackend()
    await userEvent.click(await planButton())
    await waitFor(() => expect(headers).toEqual([null]))
  })
})

describe('the Run tab', () => {
  it('lists only the environments whose label the job permits, each with its label', async () => {
    mockState().jobs.find((job) => job.id === 1)!.definition!.labels = ['dev', 'prod']
    renderRunTab(1)
    const select = await environmentSelect()
    const options = await optionLabels(userEvent, select)
    expect(options).toEqual(['hetzner-01 (dev)', 'hetzner-02 (dev)', 'hetzner-03 (dev)', 'prod-01 (prod)'])
  })

  it.each<[string, () => void]>([
    [
      'treats a null unavailable map as empty, as Go sends a nil map',
      async () => {
        const image = { tag: '1.9.4', digest: 'sha256:1.9.4', pushed_at: '2026-11-26T12:00:00Z' }
        server.use(
          http.get('/api/v1/jobs/deploy-portal/versions', () =>
            HttpResponse.json({ groups: { portal: { common: ['1.9.4'], services: { 'backend-api': [image] }, unavailable: null } } }),
          ),
        )
        renderRunTab(3)
        expect(await planButton()).toBeInTheDocument()
        expect(await portalGroup()).toBeChecked()
        expect(screen.getByText('1 of 2 selected')).toBeInTheDocument()
      },
    ],
    [
      'treats a null services map as empty',
      async () => {
        server.use(
          http.get('/api/v1/jobs/deploy-portal/versions', () =>
            HttpResponse.json({ groups: { portal: { common: null, services: null, unavailable: { billing: 'not in this environment' } } } }),
          ),
        )
        renderRunTab(3)
        expect(await planButton()).toBeInTheDocument()
        expect(screen.queryByText(/something went wrong/i)).not.toBeInTheDocument()
      },
    ],
  ])('%s', (_name, check) => check());

  it('keeps the environment choice in the URL beside the tab', async () => {
    const view = renderRunTab(3)
    await chooseOption(userEvent, await environmentSelect(), 'hetzner-02')
    expect(new URLSearchParams(view.location().search).get('env')).toBe('hetzner-02')
    expect(new URLSearchParams(view.location().search).get('tab')).toBe('run')
  })

  it('keeps the form and the choices while another environment loads', async () => {
    let release = () => {}
    portalVersions(new Promise<void>((resolve) => (release = resolve)))
    renderRunTab(3)
    await portalGroup()
    await pickVersion('Portal services', '1.9.4')
    await chooseOption(userEvent, screen.getByRole('combobox', { name: 'Portal services version' }), '1.9.3')
    await userEvent.click(screen.getByRole('button', { name: 'Change version of billing' }))
    await chooseOption(userEvent, screen.getByRole('combobox', { name: 'Version for billing' }), '2.4.0')
    await chooseOption(userEvent, await environmentSelect(), 'hetzner-02')
    // No blank loading page in between: the group stays on screen and running waits for the new versions.
    expect(screen.getByRole('checkbox', { name: /Portal services/ })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Run' })).toBeDisabled()
    expect(screen.getByText('Reading the versions in hetzner-02…')).toBeInTheDocument()
    release()
    await waitFor(() => expect(screen.getByRole('button', { name: 'Run' })).toBeEnabled())
    expect(selectedValue(screen.getByRole('combobox', { name: 'Portal services version' }))).toBe('1.9.3')
    await userEvent.click(screen.getByRole('button', { name: 'Run' }))
    await waitFor(() => expect(created()).toHaveLength(1))
    expect(created()[0]!.body).toEqual({
      environment: 'hetzner-02',
      selection: { portal: { version: '1.9.3', services: { 'backend-api': '1.9.3', billing: '2.4.0' } } },
      start: true,
    })
  })

  it('leaves the version unchosen when the new environment lacks the chosen one', async () => {
    portalVersions()
    renderRunTab(3, '&env=hetzner-03')
    await portalGroup()
    await chooseOption(userEvent, screen.getByRole('combobox', { name: 'Portal services version' }), '1.9.2')
    await chooseOption(userEvent, await environmentSelect(), 'hetzner-01')
    await waitFor(() => expect(selectedValue(screen.getByRole('combobox', { name: 'Portal services version' }))).toBe(''))
    expect(screen.getByRole('button', { name: 'Run' })).toBeDisabled()
  })

  it('starts with every service selected and no version chosen, and cannot run until one is', async () => {
    portalVersions()
    renderRunTab(3)
    expect(await portalGroup()).toBeChecked()
    expect(screen.getByText('2 of 2 selected')).toBeInTheDocument()
    const version = screen.getByRole('combobox', { name: 'Portal services version' })
    expect(selectedValue(version)).toBe('')
    expect(screen.getByRole('button', { name: 'Run' })).toBeDisabled()
    expect(screen.getByText('Choose a version for Portal services to plan the run.')).toBeInTheDocument()
    expect(screen.getByText(/Portal services: 2 services no version chosen/)).toBeInTheDocument()
    const options = await optionLabels(userEvent, version)
    expect(options).toEqual(['Choose a version', '1.9.4 (newest)', '1.9.3'])
    await pickVersion('Portal services', '1.9.4')
    expect(screen.getByRole('button', { name: 'Run' })).toBeEnabled()
    expect(screen.queryByText(/Choose a version for/)).not.toBeInTheDocument()
  })

  it('counts the selected services of a group when one is unticked', async () => {
    portalVersions()
    renderRunTab(3)
    await portalGroup()
    await pickVersion('Portal services', '1.9.4')
    await userEvent.click(screen.getByRole('checkbox', { name: 'billing' }))
    expect(screen.getByText('1 of 2 selected')).toBeInTheDocument()
    expect(screen.getByRole('checkbox', { name: /Portal services/ })).not.toBeChecked()
    await userEvent.click(screen.getByRole('button', { name: 'Run' }))
    await waitFor(() => expect(created()).toHaveLength(1))
    expect(created()[0]!.body).toEqual({
      environment: 'hetzner-01',
      selection: { portal: { version: '1.9.4', services: { 'backend-api': '1.9.4' } } },
      start: true,
    })
  })

  it('posts a version override for one service', async () => {
    portalVersions()
    renderRunTab(3)
    await portalGroup()
    await pickVersion('Portal services', '1.9.4')
    await userEvent.click(screen.getByRole('button', { name: 'Change version of billing' }))
    await chooseOption(userEvent, screen.getByRole('combobox', { name: 'Version for billing' }), '2.4.0')
    expect(screen.getByText('2.4.0', { selector: '.run-pill-override' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Run' }))
    await waitFor(() => expect(created()).toHaveLength(1))
    expect(created()[0]!.body).toEqual({
      environment: 'hetzner-01',
      selection: { portal: { version: '1.9.4', services: { 'backend-api': '1.9.4', billing: '2.4.0' } } },
      start: true,
    })
  })

  it('names every selected service even when nothing is overridden or unticked (the engine selects only named services), and goes to the new run', async () => {
    const view = renderRunTab(1)
    await chooseOption(userEvent, await screen.findByRole('combobox', { name: 'Backend services version' }), '1.9.2')
    await userEvent.click(await planButton())
    expect(await screen.findByText('Run page')).toBeInTheDocument()
    expect(created()[0]!.body).toEqual({ environment: 'hetzner-01', selection: { backends: { version: '1.9.2', services: { 'backend-api': '1.9.2' } } }, start: true })
    expect(view.location().pathname).toBe('/runs/110')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(created()).toHaveLength(1)
  })

  it('disables a service that does not exist in the environment and says why', async () => {
    portalVersions()
    renderRunTab(3, '&env=hetzner-03')
    await portalGroup()
    await pickVersion('Portal services', '1.9.4')
    const billing = screen.getByRole('checkbox', { name: 'billing' })
    expect(billing).toBeDisabled()
    expect(billing).not.toBeChecked()
    expect(screen.getByText(/not in this environment/)).toBeInTheDocument()
    expect(screen.getByText('1 of 2 selected')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Run' }))
    await waitFor(() => expect(created()).toHaveLength(1))
    expect(created()[0]!.body).toEqual({
      environment: 'hetzner-03',
      selection: { portal: { version: '1.9.4', services: { 'backend-api': '1.9.4' } } },
      start: true,
    })
  })

  it('lists every service of a group without a click, one row each', async () => {
    portalVersions()
    renderRunTab(3)
    await portalGroup()
    await pickVersion('Portal services', '1.9.4')
    expect(screen.queryByRole('button', { name: 'Choose services' })).not.toBeInTheDocument()
    const rows = within(screen.getByRole('table', { name: 'Portal services services' })).getAllByRole('row').slice(1)
    expect(rows.map((row) => within(row).getByRole('checkbox').getAttribute('aria-label'))).toEqual(['backend-api', 'billing'])
    expect(within(rows[0]!).getByText('group version')).toBeInTheDocument()
  })

  it('lists a service the environment lacks last, unticked, with the reason', async () => {
    portalVersions()
    mockState().jobs.find((job) => job.id === 3)!.definition!.groups[0]!.services = ['billing', 'backend-api']
    renderRunTab(3, '&env=hetzner-03')
    await portalGroup()
    await pickVersion('Portal services', '1.9.4')
    const rows = within(screen.getByRole('table', { name: 'Portal services services' })).getAllByRole('row').slice(1)
    expect(rows.map((row) => within(row).getByRole('checkbox').getAttribute('aria-label'))).toEqual(['backend-api', 'billing'])
    expect(within(rows[1]!).getByRole('checkbox')).toBeDisabled()
    expect(within(rows[1]!).getByText('Not available: not in this environment')).toBeInTheDocument()
  })

  it('puts a service back on the group version with Reset', async () => {
    portalVersions()
    renderRunTab(3)
    await portalGroup()
    await pickVersion('Portal services', '1.9.4')
    await userEvent.click(screen.getByRole('button', { name: 'Change version of billing' }))
    await chooseOption(userEvent, screen.getByRole('combobox', { name: 'Version for billing' }), '2.4.0')
    await userEvent.click(screen.getByRole('button', { name: 'Reset version of billing' }))
    await userEvent.click(screen.getByRole('button', { name: 'Run' }))
    await waitFor(() => expect(created()).toHaveLength(1))
    expect(created()[0]!.body).toMatchObject({ selection: { portal: { version: '1.9.4', services: { 'backend-api': '1.9.4', billing: '1.9.4' } } } })
  })

  describe('the buttons that set every version at once', () => {
    function taggedVersions(common: string[]) {
      const image = (tag: string) => ({ tag, digest: `sha256:${tag}`, pushed_at: '2026-11-26T12:00:00Z' })
      server.use(
        http.get('/api/v1/jobs/deploy-portal/versions', () =>
          HttpResponse.json({
            groups: { portal: { common, services: { 'backend-api': [...common, 'extra'].map(image), billing: common.map(image) }, unavailable: {} } },
          }),
        ),
      )
    }

    it('sets the group to dev, and to the highest v tag compared as numbers', async () => {
      taggedVersions(['alexd___HY-1103', 'dev', 'v2.9.4', 'v2.213.0', 'v2.212.1', 'v3.0.0-rc.1'])
      renderRunTab(3)
      const version = await screen.findByRole('combobox', { name: 'Portal services version' })
      expect(selectedValue(version)).toBe('')
      await userEvent.click(screen.getByRole('button', { name: 'Set to v2.213.0' }))
      expect(selectedValue(version)).toBe('v2.213.0')
      await userEvent.click(screen.getByRole('button', { name: 'Set to dev' }))
      expect(selectedValue(version)).toBe('dev')
    })

    it('keeps the version chosen for one service and sets the rest of the group', async () => {
      taggedVersions(['dev', 'v1.2.0', 'v1.1.0'])
      renderRunTab(3)
      await portalGroup()
      await userEvent.click(screen.getByRole('button', { name: 'Change version of billing' }))
      await chooseOption(userEvent, screen.getByRole('combobox', { name: 'Version for billing' }), 'v1.1.0')
      await userEvent.click(screen.getByRole('button', { name: 'Set to dev' }))
      expect(screen.getByText('v1.1.0', { selector: '.run-pill-override' })).toBeInTheDocument()
      await userEvent.click(screen.getByRole('button', { name: 'Run' }))
      await waitFor(() => expect(created()).toHaveLength(1))
      expect(created()[0]!.body).toMatchObject({ selection: { portal: { version: 'dev', services: { 'backend-api': 'dev', billing: 'v1.1.0' } } } })
    })

    it('is disabled when a group does not have the tag, and says so', async () => {
      taggedVersions(['feature-x'])
      renderRunTab(3)
      await portalGroup()
      expect(screen.getByRole('button', { name: 'Set to dev' })).toBeDisabled()
      expect(screen.getByRole('button', { name: 'Set to latest v tag' })).toBeDisabled()
      expect(screen.getByText('Not every group has a dev or vX.Y.Z version.')).toBeInTheDocument()
    })
  })

  it('disables the button while nothing is selected', async () => {
    portalVersions()
    renderRunTab(3)
    await userEvent.click(await portalGroup())
    expect(screen.getByText('0 of 2 selected')).toBeInTheDocument()
    expect(screen.getByText('Nothing is selected yet')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Run' })).toBeDisabled()
    expect(created()).toHaveLength(0)
  })

  describe('a group whose steps deploy no version', () => {
    // Job 2 has one group, "billing". Here its steps only restart the service, so the API says it needs no version.
    const makeBillingVersionless = () => {
      mockState().jobs.find((job) => job.id === 2)!.definition!.groups[0]!.needs_version = false
    }

    it('shows its services with no version picker and plans without a version', async () => {
      makeBillingVersionless()
      renderRunTab(2)
      expect(await screen.findByRole('checkbox', { name: /billing/ })).toBeChecked()
      expect(screen.queryByRole('combobox', { name: /version/i })).not.toBeInTheDocument()
      expect(screen.queryByRole('button', { name: /^Set to/ })).not.toBeInTheDocument()
      expect(screen.getByText('billing: 1 service')).toBeInTheDocument()
      expect(screen.queryByText(/no version that all its services share/)).not.toBeInTheDocument()
      await userEvent.click(await planButton())
      await waitFor(() => expect(created()).toHaveLength(1))
      expect(created()[0]!.body).toEqual({ environment: 'hetzner-01', selection: { billing: { version: '', services: { billing: '' } } }, start: true })
    })

    it('does not offer a version override for one of its services', async () => {
      const job = mockState().jobs.find((candidate) => candidate.id === 3)!
      job.definition!.groups[0]!.needs_version = false
      renderRunTab(3)
      await portalGroup()
        expect(screen.getByRole('checkbox', { name: 'billing' })).toBeChecked()
      expect(screen.queryByRole('button', { name: 'Change version of billing' })).not.toBeInTheDocument()
      expect(screen.queryByRole('combobox', { name: 'Version for billing' })).not.toBeInTheDocument()
    })

    it('leaves the version of a deploy group beside it required', async () => {
      const job = mockState().jobs.find((candidate) => candidate.id === 3)!
      job.definition!.groups = [
        { id: 'portal', label: 'Portal services', services: ['backend-api'], needs_version: true, line: 6 },
        { id: 'ops', label: 'Operations', services: ['billing'], needs_version: false, line: 9 },
      ]
      server.use(
        http.get('/api/v1/jobs/deploy-portal/versions', () =>
          HttpResponse.json({
            groups: { portal: { common: [], services: { 'backend-api': [] }, unavailable: {} }, ops: { common: [], services: { billing: [] }, unavailable: {} } },
          }),
        ),
      )
      renderRunTab(3)
      expect(await screen.findByRole('checkbox', { name: /Operations/ })).toBeChecked()
      expect(screen.getByRole('combobox', { name: 'Portal services version' })).toBeInTheDocument()
      expect(screen.queryByRole('combobox', { name: 'Operations version' })).not.toBeInTheDocument()
      expect(screen.getByText(/has no version that all its services share/)).toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Run' })).toBeDisabled()
      // Without the deploy group the version-less one plans on its own.
      await userEvent.click(screen.getByRole('checkbox', { name: /Portal services/ }))
      expect(screen.getByRole('button', { name: 'Run' })).toBeEnabled()
    })
  })

  it('summarises the selection and warns when the label needs approval', async () => {
    renderRunTab(1, '&env=prod-01')
    expect(await screen.findByText(/This job needs approval in prod/)).toBeInTheDocument()
    expect(screen.getByText('1 service selected')).toBeInTheDocument()
    await pickBackend()
    expect(screen.getByText('Backend services: 1 service at 1.9.4')).toBeInTheDocument()
  })

  it('confirms first when the label needs approval, and says the run will wait for it', async () => {
    renderRunTab(1, '&env=prod-01')
    await pickBackend()
    await userEvent.click(await planButton())
    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveTextContent(/wait for approval/i)
    expect(created()).toHaveLength(0)
    await userEvent.click(within(dialog).getByRole('button', { name: 'Go back' }))
    expect(created()).toHaveLength(0)
    await pickBackend()
    await userEvent.click(await planButton())
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Run and wait for approval' }))
    expect(await screen.findByText('Run page')).toBeInTheDocument()
    expect(created()).toHaveLength(1)
    expect((created()[0]!.body as { start: boolean }).start).toBe(true)
  })

  it('shows the problems of a 422 next to the form and stays on the page', async () => {
    server.use(
      http.post('/api/v1/jobs/:id/runs', () =>
        HttpResponse.json(
          {
            error: {
              code: 'invalid',
              message: 'the selection cannot be planned',
              problems: [{ file: 'jobs/deploy-backend.yaml', line: 6, message: 'service "backend-api" has no config for hetzner-01' }],
            },
          },
          { status: 422 },
        ),
      ),
    )
    renderRunTab(1)
    await pickBackend()
    await userEvent.click(await planButton())
    const alert = await screen.findByRole('alert')
    expect(within(alert).getByText('service "backend-api" has no config for hetzner-01')).toBeInTheDocument()
    expect(within(alert).getByText('jobs/deploy-backend.yaml:6')).toBeInTheDocument()
    expect(screen.queryByText('Run page')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Run' })).toBeEnabled()
  })

  it('shows another failure as a message and stays on the page', async () => {
    failNext('POST', '/api/v1/jobs/deploy-backend/runs', 500, 'internal', 'The database is down')
    renderRunTab(1)
    await pickBackend()
    await userEvent.click(await planButton())
    expect(await screen.findByText('The database is down')).toBeInTheDocument()
  })

  it('is read-only without the run permission for the label', async () => {
    renderRunTab(1, '', viewerMe)
    expect(await screen.findByText('Your role may not run jobs in dev')).toBeInTheDocument()
    expect(await screen.findByRole('checkbox', { name: /Backend services/ })).toBeDisabled()
    expect(screen.getByRole('combobox', { name: 'Backend services version' })).toBeDisabled()
    expect(screen.queryByRole('button', { name: 'Run' })).not.toBeInTheDocument()
  })

  it('allows a label the person has a grant for and not another', async () => {
    renderRunTab(1, '&env=prod-01', qaMe)
    expect(await screen.findByText('Your role may not run jobs in prod')).toBeInTheDocument()
    await chooseOption(userEvent, await environmentSelect(), 'hetzner-01')
    await waitFor(() => expect(screen.queryByText(/Your role may not run jobs/)).not.toBeInTheDocument())
    await pickBackend()
    expect(screen.getByRole('button', { name: 'Run' })).toBeEnabled()
  })

  it('says why a job that was never read cannot be run, instead of showing the form', async () => {
    renderRunTab(4)
    expect(await screen.findByText(/This job cannot be run/)).toBeInTheDocument()
    expect(screen.queryByRole('combobox', { name: 'Environment' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Run' })).not.toBeInTheDocument()
  })

  it('shows the freeze banner for a frozen environment', async () => {
    renderRunTab(1, '&env=prod-01')
    expect(await screen.findByText(/Deployments to prod-01 are frozen until .*: Quarter-end change freeze/)).toBeInTheDocument()
  })

  it('shows a loading state while the versions load', async () => {
    delayNext('GET', '/api/v1/jobs/deploy-backend/versions', 200)
    renderRunTab(1)
    await environmentSelect()
    expect(await screen.findByRole('status')).toBeInTheDocument()
    expect(await planButton()).toBeInTheDocument()
  })

  it('shows an error with a retry when the versions cannot be read', async () => {
    failNext('GET', '/api/v1/jobs/deploy-backend/versions', 502, 'upstream', 'ECR did not answer')
    renderRunTab(1)
    expect(await screen.findByText('ECR did not answer')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Run' })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }))
    expect(await planButton()).toBeInTheDocument()
  })

  it('addresses the job by its id, never by its row number, when it reads versions and starts a run', async () => {
    renderRunTab(1)
    await pickBackend()
    await userEvent.click(await planButton())
    await waitFor(() => expect(created()).toHaveLength(1))
    const paths = requests.map((request) => request.path)
    expect(paths).toContain('/api/v1/jobs/deploy-backend/versions')
    expect(paths).toContain('/api/v1/jobs/deploy-backend/runs')
    expect(paths).not.toContain('/api/v1/jobs/1/versions')
    expect(paths).not.toContain('/api/v1/jobs/1/runs')
  })

  describe('with a service that has no ECS service', () => {
    const reason = 'has no versions: no ecr_repository and no versions.from'

    it('offers no version picker in a group that needs none and can plan it', async () => {
      mockState().jobs.find((job) => job.id === 3)!.definition!.groups = [
        { id: 'portal', label: 'Portal services', services: ['site'], needs_version: false, line: 6 },
      ]
      server.use(
        http.get('/api/v1/jobs/deploy-portal/versions', () =>
          HttpResponse.json({ groups: { portal: { common: [], services: { site: [] }, unavailable: {} } } }),
        ),
      )
      renderRunTab(3)
      expect(await portalGroup()).toBeChecked()
      expect(screen.queryByRole('combobox', { name: /version/i })).not.toBeInTheDocument()
      expect(await planButton()).toBeEnabled()
    })

    it('lists the versions the server read from versions.from and plans the one chosen', async () => {
      const object = (tag: string) => ({ tag, digest: '', pushed_at: '2026-11-26T12:00:00Z' })
      mockState().jobs.find((job) => job.id === 3)!.definition!.groups = [
        { id: 'portal', label: 'Portal services', services: ['site'], needs_version: true, line: 6 },
      ]
      server.use(
        http.get('/api/v1/jobs/deploy-portal/versions', () =>
          HttpResponse.json({ groups: { portal: { common: ['2.0.0', '1.9.0'], services: { site: ['2.0.0', '1.9.0'].map(object) }, unavailable: {} } } }),
        ),
      )
      renderRunTab(3)
      expect(selectedValue(await screen.findByRole('combobox', { name: 'Portal services version' }))).toBe('')
      await pickVersion('Portal services', '2.0.0')
      await userEvent.click(await planButton())
      await waitFor(() => expect(created()).toHaveLength(1))
      expect(created()[0]!.body).toMatchObject({ selection: { portal: { version: '2.0.0', services: { site: '2.0.0' } } } })
    })

    it('says in plain words why a service with neither ECR nor versions.from cannot be run', async () => {
      mockState().jobs.find((job) => job.id === 3)!.definition!.groups = [
        { id: 'portal', label: 'Portal services', services: ['site'], needs_version: true, line: 6 },
      ]
      server.use(
        http.get('/api/v1/jobs/deploy-portal/versions', () =>
          HttpResponse.json({ groups: { portal: { common: [], services: {}, unavailable: { site: reason } } } }),
        ),
      )
      renderRunTab(3)
      expect(await screen.findByText(`Not available: ${reason}`)).toBeInTheDocument()
    })
  })
})
