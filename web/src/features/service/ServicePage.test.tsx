import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { Route, Routes } from 'react-router-dom'
import type { Me, ServicePage as ServicePageBody } from '../../api/types'
import { runningCell, servicePageFixture } from '../../test/handlers'
import { renderApp } from '../../test/render'
import { adminMe, mockState, server, viewerMe } from '../../test/server'
import { assistantStatusFixture } from '../../test/fixtures'
import { AssistantContext, type AssistantApi } from '../assistant/context'
import { S } from '../assistant/strings'
import { ServicePage } from './ServicePage'

const path = '/api/v1/services/backend-api'

function show(me?: Me) {
  return renderApp(
    <Routes>
      <Route path="/services/:name" element={<ServicePage />} />
      <Route path="/runs/:id" element={<p>The run page</p>} />
    </Routes>,
    { route: '/services/backend-api', me },
  )
}

function answer(change: (page: ServicePageBody) => void) {
  const service = mockState().services.find((candidate) => candidate.name === 'backend-api')!
  const page = servicePageFixture(service)
  change(page)
  server.use(http.get(path, () => HttpResponse.json(page)))
}

const restorer = (scope: Partial<Me['grants'][number]> = {}): Me => ({
  ...viewerMe,
  id: 77,
  name: 'Restorer',
  grants: [{ action: 'restore', label: '', environment: '', folder_id: 0, ...scope }],
})

const card = (environment: string) => screen.getByRole('region', { name: `Running in ${environment}` })

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-11-28T12:00:00Z') })
})
afterEach(() => {
  vi.useRealTimers()
})

describe('the service page', () => {
  it('names the service and shows the facts of its inventory entry', async () => {
    show()
    expect(await screen.findByRole('heading', { level: 1, name: 'backend-api' })).toBeInTheDocument()
    expect(screen.getByText('Version pattern')).toBeInTheDocument()
    expect(screen.getByText('Sorted by')).toBeInTheDocument()
  })

  it('has a breadcrumb back to the services in the inventory', async () => {
    show()
    await screen.findByRole('heading', { level: 1, name: 'backend-api' })
    expect(screen.getByRole('link', { name: 'Inventory' })).toHaveAttribute('href', '/inventory?tab=services')
    expect(screen.queryByRole('link', { name: 'Versions' })).not.toBeInTheDocument()
  })

  it('leaves out the inventory link and the definition for a person without view_inventory', async () => {
    show(viewerMe)
    expect(await screen.findByRole('heading', { level: 1, name: 'backend-api' })).toBeInTheDocument()
    await screen.findByRole('region', { name: 'Running in hetzner-01' })
    expect(screen.queryByRole('link', { name: 'Inventory' })).not.toBeInTheDocument()
    expect(screen.queryByText('ECS service')).not.toBeInTheDocument()
  })

  it('shows one card per environment with its version, markers, task definition and read time', async () => {
    show()
    const dev = within(await screen.findByRole('region', { name: 'Running in hetzner-01' }))
    expect(dev.getByText('dev')).toBeInTheDocument()
    expect(dev.getByText('1.4.2')).toHaveClass('mono')
    expect(dev.getByText('billing-api:142')).toBeInTheDocument()
    expect(dev.getByText('read 2 minutes ago')).toBeInTheDocument()
    expect(dev.queryByText('Not deployed by Yumdrake')).not.toBeInTheDocument()
    const prod = within(card('prod-01'))
    expect(prod.getByText('1.4.1')).toBeInTheDocument()
    expect(prod.getByText('Not deployed by Yumdrake')).toBeInTheDocument()
  })

  it('says when an environment could not be read or is not set up, without hiding the others', async () => {
    answer((page) => {
      page.environments[0]!.cell = { ...runningCell(''), state: 'error', error: 'AccessDenied' }
      page.environments[1]!.cell = { ...runningCell(''), state: 'absent' }
    })
    show()
    await screen.findByRole('region', { name: 'Running in hetzner-01' })
    expect(within(card('hetzner-01')).getByText('Could not read')).toBeInTheDocument()
    expect(within(card('hetzner-01')).getByText('AccessDenied')).toHaveClass('mono')
    expect(within(card('prod-01')).getByText('Not set up')).toBeInTheDocument()
  })

  it('shows the inventory block for the service', async () => {
    show()
    await screen.findByRole('region', { name: 'Running in hetzner-01' })
    expect(await screen.findAllByText('ECS service')).not.toHaveLength(0)
  })

  it('answers with the not found page for a service that does not exist', async () => {
    renderApp(
      <Routes>
        <Route path="/services/:name" element={<ServicePage />} />
      </Routes>,
      { route: '/services/nope' },
    )
    expect(await screen.findByRole('heading', { name: 'Page not found' })).toBeInTheDocument()
  })
})

describe('deployments and config history', () => {
  it('lists deployments with links to their runs', async () => {
    show()
    const table = await screen.findByRole('table', { name: 'Deployments' })
    const row = within(table).getAllByRole('row')[1]!
    expect(within(row).getByRole('link', { name: '#12' })).toHaveAttribute('href', '/runs/12')
    expect(within(row).getByText('hetzner-01')).toBeInTheDocument()
    expect(within(row).getByText('1.4.2')).toHaveClass('mono')
    expect(within(row).getByText('Succeeded')).toBeInTheDocument()
    expect(within(row).getByText('Ada')).toBeInTheDocument()
  })

  it('filters the deployments by state and sorts them from the header', async () => {
    const user = userEvent.setup()
    answer((page) => {
      const first = page.deployments[0]!
      page.deployments = [
        { ...first, run_id: 12, leg_id: 1, environment: 'hetzner-02', state: 'succeeded' },
        { ...first, run_id: 13, leg_id: 2, environment: 'hetzner-01', state: 'failed' },
      ]
    })
    show()
    const table = await screen.findByRole('table', { name: 'Deployments' })
    const runs = () => within(table).getAllByRole('row').slice(1).map((row) => within(row).getAllByRole('cell')[0]?.textContent)
    expect(runs()).toEqual(['#12', '#13'])
    await user.click(within(table).getByRole('button', { name: 'Environment' }))
    expect(runs()).toEqual(['#13', '#12'])
    const bar = within(screen.getAllByRole('group', { name: 'Filter and sort' })[0]!)
    await user.click(bar.getByRole('button', { name: 'State' }))
    await user.click(within(screen.getByRole('dialog', { name: 'State' })).getByRole('checkbox', { name: /^Failed/ }))
    expect(runs()).toEqual(['#13'])
  })

  it('keeps the order the server sent the deployments in until a sort is chosen', async () => {
    answer((page) => {
      const first = page.deployments[0]!
      page.deployments = [
        { ...first, run_id: 12, leg_id: 1, at: '2026-11-20T10:00:00Z' },
        { ...first, run_id: 13, leg_id: 2, at: '2026-11-25T10:00:00Z' },
        { ...first, run_id: 11, leg_id: 3, at: '2026-11-22T10:00:00Z' },
      ]
    })
    show()
    const table = await screen.findByRole('table', { name: 'Deployments' })
    const runs = () => within(table).getAllByRole('row').slice(1).map((row) => within(row).getAllByRole('cell')[0]?.textContent)
    expect(runs()).toEqual(['#12', '#13', '#11'])
    await userEvent.click(within(table).getByRole('button', { name: 'When' }))
    expect(runs()).not.toEqual(['#12', '#13', '#11'])
  })

  it('words the State choices like the status pills', async () => {
    const user = userEvent.setup()
    answer((page) => {
      const first = page.deployments[0]!
      page.deployments = [{ ...first, run_id: 12, leg_id: 1, state: 'pending' }]
    })
    show()
    await screen.findByRole('table', { name: 'Deployments' })
    const bar = within(screen.getAllByRole('group', { name: 'Filter and sort' })[0]!)
    await user.click(bar.getByRole('button', { name: 'State' }))
    expect(within(screen.getByRole('dialog', { name: 'State' })).getByRole('checkbox', { name: /^Not started/ })).toBeInTheDocument()
  })

  it('says so when there are no deployments', async () => {
    answer((page) => {
      page.deployments = []
    })
    show()
    expect(await screen.findByText('No deployments yet')).toBeInTheDocument()
  })

  it('lists one config row per item with the destination as its title and the checksum in mono', async () => {
    answer((page) => {
      page.config[0]!.items.push({ kind: 'toml', name: 'app.toml', destination: '/etc/app/app.toml', checksum: '0123456789ab' })
    })
    show()
    const table = await screen.findByRole('table', { name: 'Config history' })
    const rows = within(table).getAllByRole('row').slice(1)
    expect(rows).toHaveLength(2)
    expect(within(rows[0]!).getByRole('link', { name: '#12' })).toHaveAttribute('href', '/runs/12')
    expect(within(rows[0]!).getByText('app.env')).toHaveAttribute('title', '/etc/app/app.env')
    expect(within(rows[0]!).getByText('a1b2c3d4e5f6')).toHaveClass('mono')
    expect(within(rows[1]!).getByText('app.toml')).toHaveAttribute('title', '/etc/app/app.toml')
  })

  it('says so when no config changed', async () => {
    answer((page) => {
      page.config = []
    })
    show()
    expect(await screen.findByText('No config changes recorded')).toBeInTheDocument()
  })
})

describe('Restore', () => {
  it('is shown for the person who may restore, and only where a restore source exists', async () => {
    show(restorer())
    await screen.findByRole('region', { name: 'Running in hetzner-01' })
    expect(within(card('hetzner-01')).getByRole('button', { name: 'Restore' })).toBeInTheDocument()
    // prod-01 has no restore_from_run_id in the fixture.
    expect(within(card('prod-01')).queryByRole('button', { name: 'Restore' })).not.toBeInTheDocument()
  })

  it('is not shown without the restore permission, even where a source exists', async () => {
    show(viewerMe)
    await screen.findByRole('region', { name: 'Running in hetzner-01' })
    expect(screen.queryByRole('button', { name: 'Restore' })).not.toBeInTheDocument()
  })

  it("shows Restore to a person whose restore grant is scoped to the source run's folder", async () => {
    show(restorer({ folder_id: 1 }))
    await screen.findByRole('region', { name: 'Running in hetzner-01' })
    expect(within(card('hetzner-01')).getByRole('button', { name: 'Restore' })).toBeInTheDocument()
  })

  it('follows the scope of the grant for each environment', async () => {
    answer((page) => {
      page.environments[1]!.restore_from_run_id = 9
      page.environments[1]!.restore_from_folder_id = 1
    })
    show(restorer({ label: 'prod' }))
    await screen.findByRole('region', { name: 'Running in hetzner-01' })
    expect(within(card('hetzner-01')).queryByRole('button', { name: 'Restore' })).not.toBeInTheDocument()
    expect(within(card('prod-01')).getByRole('button', { name: 'Restore' })).toBeInTheDocument()
  })

  it('hides Restore and says why when the cross-account rule refuses it', async () => {
    const refusal = 'this job changes AWS account 222222222222 (step "publish"), and you may not run jobs in prod-b there'
    answer((page) => {
      page.environments[0]!.restore_refusal = refusal
    })
    show(restorer())
    const region = await screen.findByRole('region', { name: 'Running in hetzner-01' })
    expect(await within(region).findByText(refusal)).toBeInTheDocument()
    expect(within(region).queryByRole('button', { name: 'Restore' })).not.toBeInTheDocument()
  })

  it('asks first, then plans a restore of this service from the source run and opens the new run', async () => {
    const user = userEvent.setup()
    const posted: unknown[] = []
    server.use(
      http.post('/api/v1/runs/12/restore', async ({ request }) => {
        posted.push(await request.json())
        return HttpResponse.json({ id: 200 }, { status: 201 })
      }),
    )
    const { location } = show(restorer())
    await user.click(await within(await screen.findByRole('region', { name: 'Running in hetzner-01' })).findByRole('button', { name: 'Restore' }))
    const dialog = screen.getByRole('dialog', { name: 'Restore 1 service?' })
    expect(dialog).toHaveTextContent('This restores backend-api to what they ran before and starts the restore now. Nothing waits for a second click.')
    expect(posted).toEqual([])
    await user.click(within(dialog).getByRole('button', { name: 'Restore now' }))
    expect(await screen.findByText('The run page')).toBeInTheDocument()
    expect(posted).toEqual([{ services: ['backend-api'], start: true }])
    expect(location().pathname).toBe('/runs/200')
  })

  it('says the restore waits for approval when the source run needed approval', async () => {
    const user = userEvent.setup()
    server.use(http.get('/api/v1/runs/12', () => HttpResponse.json({ id: 12, approval_required: true })))
    show(restorer())
    const region = await screen.findByRole('region', { name: 'Running in hetzner-01' })
    await user.click(await within(region).findByRole('button', { name: 'Restore' }))
    const dialog = await screen.findByRole('dialog', { name: 'Restore 1 service?' })
    await vi.waitFor(() => expect(dialog).toHaveTextContent('This restores backend-api to what they ran before. It waits for approval before it starts.'))
    expect(dialog).not.toHaveTextContent('Nothing waits for a second click')
  })

  it('shows what went wrong and stays on the page when the restore is refused', async () => {
    const user = userEvent.setup()
    server.use(
      http.post('/api/v1/runs/12/restore', () =>
        HttpResponse.json({ error: { code: 'conflict', message: 'nothing in it can be restored' } }, { status: 409 }),
      ),
    )
    show(restorer())
    await user.click(await within(await screen.findByRole('region', { name: 'Running in hetzner-01' })).findByRole('button', { name: 'Restore' }))
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Restore now' }))
    expect(await screen.findByText('nothing in it can be restored')).toBeInTheDocument()
    expect(screen.queryByText('The run page')).not.toBeInTheDocument()
  })
})

describe('a service without an ECS service', () => {
  it('says not applicable instead of an error, and shows vars, the versions source and the TOML account', async () => {
    answer((page) => {
      page.service.versions = { ...page.service.versions, from: 's3://builds/{version}/{service}.zip', account: '555566667777' }
      page.service.environments['hetzner-01'] = {
        ecs_service: '',
        ecr_repository: '',
        vars: { SITE_BUCKET: 'site-bucket' },
        env_files: [],
        tomls: [{ name: 'site.toml', source: 'cfg/site.toml', destination: 's3://site/site.toml', line: 9, source_account: '555566667777' }],
        line: 5,
      }
      page.environments[0]!.cell = { ...runningCell(''), state: 'not_applicable' }
    })
    show()
    const dev = within(await screen.findByRole('region', { name: 'Running in hetzner-01' }))
    expect(dev.getByText('Not applicable: this service has no ECS service')).toBeInTheDocument()
    expect(dev.queryByText('Could not read')).not.toBeInTheDocument()
    expect(dev.queryByText('Unknown version')).not.toBeInTheDocument()
    expect(await screen.findByText('SITE_BUCKET = site-bucket')).toBeInTheDocument()
    expect(screen.getByText(/s3:\/\/builds\/\{version\}\/\{service\}\.zip \(account 555566667777\)/)).toBeInTheDocument()
    expect(screen.getByText('read with account 555566667777')).toBeInTheDocument()
    expect(screen.getByText(/No ECS service: this service is not deployed to ECS/)).toBeInTheDocument()
  })
})

describe('a service with a health block', () => {
  it('shows the address and what its answer must be', async () => {
    answer((page) => {
      page.service.environments['hetzner-01'] = {
        ecs_service: '',
        ecr_repository: '',
        health: { url: 'https://api.dev-01.example.com/health', expect_status: 204, expect_text: 'ok', line: 8 },
        env_files: [],
        tomls: [],
        line: 5,
      }
    })
    show()
    expect(await screen.findByText('Health address https://api.dev-01.example.com/health must answer 204 and contain "ok"')).toBeInTheDocument()
  })
})

describe('a service with only Auto Scaling groups', () => {
  it('names the groups the environment selects instead of saying it is not deployed to ECS', async () => {
    answer((page) => {
      page.service.environments['hetzner-01'] = {
        ecs_service: '',
        ecr_repository: '',
        asg: { region: 'eu-west-1', tags: { Role: 'workers' }, line: 6 },
        env_files: [],
        tomls: [],
        line: 5,
      }
      page.environments[0]!.cell = { ...runningCell(''), state: 'not_applicable' }
    })
    show()
    expect(await screen.findByText('Auto Scaling groups with tags Role=workers in eu-west-1')).toBeInTheDocument()
    expect(screen.queryByText(/No ECS service: this service is not deployed to ECS/)).not.toBeInTheDocument()
  })
})

describe('Check deploy on the service page', () => {
  const assistant = (visible: boolean, open = vi.fn(), featuresOff: string[] = []): AssistantApi => ({
    status: featuresOff.length > 0 ? { ...assistantStatusFixture, features_off: featuresOff } : undefined,
    visible,
    open,
    setPage: () => {},
    focus: null,
    setFocus: () => {},
  })
  const showWith = (api: AssistantApi, me: Me = adminMe) =>
    renderApp(
      <AssistantContext.Provider value={api}>
        <Routes>
          <Route path="/services/:name" element={<ServicePage />} />
        </Routes>
      </AssistantContext.Provider>,
      { route: '/services/backend-api', me },
    )

  it('has one button per environment that opens check_deploy for that service and environment', async () => {
    const open = vi.fn()
    showWith(assistant(true, open))
    await screen.findByRole('heading', { level: 1, name: 'backend-api' })
    expect(screen.getAllByRole('button', { name: S.checkDeploy })).toHaveLength(2)
    await userEvent.click(within(card('prod-01')).getByRole('button', { name: S.checkDeploy }))
    expect(open).toHaveBeenCalledWith({
      task: 'check_deploy',
      context: { page: 'service', service: 'backend-api', environment: 'prod-01' },
    })
  })

  it('has none when the assistant is not visible', async () => {
    showWith(assistant(false))
    await screen.findByRole('heading', { level: 1, name: 'backend-api' })
    expect(screen.queryByRole('button', { name: S.checkDeploy })).not.toBeInTheDocument()
  })

  it('has none when an admin turned check_deploy off', async () => {
    showWith(assistant(true, vi.fn(), ['check_deploy']))
    await screen.findByRole('heading', { level: 1, name: 'backend-api' })
    expect(screen.queryByRole('button', { name: S.checkDeploy })).not.toBeInTheDocument()
  })

  it('has none without use_assistant on the environment', async () => {
    showWith(assistant(true), viewerMe)
    await screen.findByRole('heading', { level: 1, name: 'backend-api' })
    expect(screen.queryByRole('button', { name: S.checkDeploy })).not.toBeInTheDocument()
  })
})
