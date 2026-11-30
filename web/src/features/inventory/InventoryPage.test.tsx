import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'
import type { Inventory } from '../../api/types'
import { renderApp } from '../../test/render'
import {
  connectionsManagerMe,
  delayNext,
  failNext,
  inventoryFixture,
  requests,
  server,
  viewerMe,
} from '../../test/server'
import { InventoryPage } from './InventoryPage'

const noSourceInventory: Inventory = {
  commit: '',
  activated_at: null,
  checked_at: null,
  sync_error: '',
  sync_error_at: null,
  rejected: null,
  accounts: [],
  environments: [],
  services: [],
  source: '',
}

function showInventory(route = '/inventory', me = viewerMe) {
  return renderApp(<InventoryPage />, { route, me })
}

async function environmentsTable() {
  return screen.findByRole('table', { name: 'Environments by account' })
}

function bodyRows(table: HTMLElement) {
  return within(table).getAllByRole('row').slice(1)
}

describe('the inventory header', () => {
  it('shows the active commit and when it was activated and last checked', async () => {
    showInventory()
    await environmentsTable()
    expect(screen.getByText('a1b2c3d')).toBeInTheDocument()
    expect(screen.getByText(/Activated/)).toBeInTheDocument()
    expect(screen.getByText(/Last checked/)).toBeInTheDocument()
  })
})

describe('the accounts tab', () => {
  it('is the default tab and shows one table for every account', async () => {
    showInventory()
    const table = await environmentsTable()
    expect(screen.getAllByRole('table')).toHaveLength(1)
    expect(within(table).getAllByRole('columnheader').map((cell) => cell.textContent)).toEqual([
      'Environment',
      'Label',
      'Config fallback',
      'Services',
    ])
    expect(screen.getByRole('tab', { name: 'Accounts', selected: true })).toBeInTheDocument()
    expect(screen.queryByRole('tab', { name: 'Environments' })).not.toBeInTheDocument()
  })

  it('groups the environments under a row per account with its id, name and environment count', async () => {
    showInventory()
    const rows = bodyRows(await environmentsTable())
    const groups = rows.filter((row) => within(row).queryAllByRole('cell').length === 1).map((row) => row.textContent)
    expect(groups).toEqual([
      '111111111111 · demo-dev · 3 environments',
      '222222222222 · Not connected · 1 environment',
      '333333333333 · demo-prod · 1 environment',
    ])
  })

  it('lists each environment under its account with label, config fallback on or off, and its services', async () => {
    showInventory()
    const rows = bodyRows(await environmentsTable()).map((row) =>
      within(row)
        .getAllByRole('cell')
        .map((cell) => cell.textContent),
    )
    expect(rows).toEqual([
      ['111111111111 · demo-dev · 3 environments'],
      ['hetzner-01', 'dev', 'on', 'backend-api · billing'],
      ['hetzner-02', 'dev', 'on', 'backend-api · billing'],
      ['hetzner-03', 'dev', 'on', 'backend-api'],
      ['222222222222 · Not connected · 1 environment'],
      ['preprod-01', 'preprod', 'off', 'backend-api · billing'],
      ['333333333333 · demo-prod · 1 environment'],
      ['prod-01', 'prod', 'off', 'backend-api · billing'],
    ])
  })

  it('says none for an environment without services', async () => {
    server.use(
      http.get('/api/v1/inventory', () =>
        HttpResponse.json({ ...inventoryFixture, services: [] }),
      ),
    )
    showInventory()
    const rows = bodyRows(await environmentsTable())
    expect(within(rows[1]!).getAllByRole('cell')[3]).toHaveTextContent('none')
  })

  it('shows accounts.yaml read-only below the table', async () => {
    showInventory()
    const table = await environmentsTable()
    const source = await screen.findByRole('region', { name: 'accounts.yaml' })
    expect(source.textContent).toBe(inventoryFixture.source)
    expect(table.compareDocumentPosition(source) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    const regions = screen.getAllByRole('region')
    expect(regions[regions.length - 1]).toBe(source)
  })

  it('shows no accounts.yaml box when the snapshot has no text for it', async () => {
    server.use(http.get('/api/v1/inventory', () => HttpResponse.json({ ...inventoryFixture, source: '' })))
    showInventory()
    await environmentsTable()
    expect(screen.queryByRole('region', { name: 'accounts.yaml' })).not.toBeInTheDocument()
  })

  it('shows an empty message when there are no accounts', async () => {
    server.use(http.get('/api/v1/inventory', () => HttpResponse.json({ ...inventoryFixture, accounts: [], environments: [] })))
    showInventory()
    expect(await screen.findByText('No AWS accounts are defined in this commit.')).toBeInTheDocument()
  })

  it('is shown in a tab panel and switches to services from the tab', async () => {
    const { location } = showInventory()
    await environmentsTable()
    expect(screen.getByRole('tabpanel')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('tab', { name: 'Services' }))
    expect(location().search).toContain('tab=services')
    expect(await screen.findByRole('table', { name: 'Services by account' })).toBeInTheDocument()
  })

  it('falls back to the accounts tab for the old ?tab=environments link', async () => {
    showInventory('/inventory?tab=environments')
    await environmentsTable()
    expect(screen.getByRole('tab', { name: 'Accounts', selected: true })).toBeInTheDocument()
  })
})

describe('a rejected newer commit', () => {
  it('warns that the last good inventory is shown, lists the problems, and keeps the old data visible', async () => {
    showInventory()
    const warning = await screen.findByText(/last good inventory/i)
    expect(warning).toBeInTheDocument()
    expect(screen.getByText('ffee001')).toBeInTheDocument()
    expect(screen.getByText('services/billing.yaml:14')).toBeInTheDocument()
    expect(screen.getByText('ecs_service is required')).toBeInTheDocument()
    expect(screen.getByText('accounts.yaml')).toBeInTheDocument()
    expect(await environmentsTable()).toBeInTheDocument()
  })

  it('shows no warning when nothing was rejected', async () => {
    server.use(http.get('/api/v1/inventory', () => HttpResponse.json({ ...inventoryFixture, rejected: null })))
    showInventory()
    await environmentsTable()
    expect(screen.queryByText(/last good inventory/i)).not.toBeInTheDocument()
  })
})

describe('no inventory source', () => {
  function withoutSource() {
    server.use(http.get('/api/v1/inventory', () => HttpResponse.json(noSourceInventory)))
  }

  it('says so and links a connections manager to the Git sources screen', async () => {
    withoutSource()
    showInventory('/inventory', connectionsManagerMe)
    expect(await screen.findByRole('heading', { name: 'No inventory source is set' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Set the inventory source' })).toHaveAttribute('href', '/admin/sources')
  })

  it('shows a rejected first commit and its problems instead of claiming no source is set', async () => {
    server.use(
      http.get('/api/v1/inventory', () =>
        HttpResponse.json({ ...noSourceInventory, rejected: inventoryFixture.rejected }),
      ),
    )
    showInventory('/inventory', connectionsManagerMe)
    expect(await screen.findByText('ecs_service is required')).toBeInTheDocument()
    expect(screen.getByText('ffee001')).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'No inventory source is set' })).not.toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'No inventory is active yet' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Set the inventory source' })).toHaveAttribute('href', '/admin/sources')
  })

  it('shows the sync error instead of claiming no source is set', async () => {
    server.use(
      http.get('/api/v1/inventory', () =>
        HttpResponse.json({ ...noSourceInventory, sync_error: 'GitHub could not be reached', sync_error_at: '2026-11-27T09:00:00Z' }),
      ),
    )
    showInventory()
    expect(await screen.findByText('GitHub could not be reached')).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'No inventory source is set' })).not.toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'No inventory is active yet' })).toBeInTheDocument()
  })

  it('tells anyone else to ask an administrator, with no link', async () => {
    withoutSource()
    showInventory()
    expect(await screen.findByRole('heading', { name: 'No inventory source is set' })).toBeInTheDocument()
    expect(screen.getByText(/Ask someone who manages connections/)).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Set the inventory source' })).not.toBeInTheDocument()
  })
})

describe('Sync from git', () => {
  it('is hidden from people who cannot manage connections, and nothing is posted', async () => {
    showInventory()
    await environmentsTable()
    expect(screen.queryByRole('button', { name: 'Sync from git' })).not.toBeInTheDocument()
    expect(requests.some((request) => request.method === 'POST')).toBe(false)
  })

  it('posts the sync and refreshes the last checked time', async () => {
    showInventory('/inventory', connectionsManagerMe)
    await environmentsTable()
    await userEvent.click(screen.getByRole('button', { name: 'Sync from git' }))
    await waitFor(() => expect(requests.some((r) => r.method === 'POST' && r.path === '/api/v1/inventory/sync')).toBe(true))
    await waitFor(() => expect(requests.filter((r) => r.method === 'GET' && r.path === '/api/v1/inventory')).toHaveLength(2))
  })

  it('shows a loading button while the sync runs', async () => {
    showInventory('/inventory', connectionsManagerMe)
    await environmentsTable()
    delayNext('POST', '/api/v1/inventory/sync', 150)
    await userEvent.click(screen.getByRole('button', { name: 'Sync from git' }))
    expect(screen.getByRole('button', { name: 'Sync from git' })).toBeDisabled()
    await waitFor(() => expect(screen.getByRole('button', { name: 'Sync from git' })).toBeEnabled())
  })

  it('shows the error next to the button when the sync fails', async () => {
    showInventory('/inventory', connectionsManagerMe)
    await environmentsTable()
    failNext('POST', '/api/v1/inventory/sync', 502, 'bad_gateway', 'GitHub could not be reached')
    await userEvent.click(screen.getByRole('button', { name: 'Sync from git' }))
    expect(await screen.findByText('GitHub could not be reached')).toBeInTheDocument()
  })
})

async function servicesTable(route = '/inventory?tab=services') {
  const view = showInventory(route)
  const table = await screen.findByRole('table', { name: 'Services by account' })
  return { ...view, table }
}

function toggleFor(table: HTMLElement, service: string, environment: string) {
  const row = within(table)
    .getAllByRole('row')
    .find((candidate) => {
      const cells = within(candidate).queryAllByRole('cell')
      return cells.length > 1 && cells[0]?.textContent === service && cells[1]?.textContent === environment
    })
  if (!row) throw new Error(`no row for ${service} in ${environment}`)
  return within(row).getByRole('button', { name: service })
}

describe('the services tab', () => {
  it('is one table with the six service columns', async () => {
    const { table } = await servicesTable()
    expect(screen.getAllByRole('table')).toHaveLength(1)
    expect(within(table).getAllByRole('columnheader').map((cell) => cell.textContent)).toEqual([
      'Service',
      'Environment',
      'ECS service',
      'ECR repository',
      'Env files',
      'TOML files',
    ])
    expect(screen.queryByRole('region', { name: 'accounts.yaml' })).not.toBeInTheDocument()
  })

  it('orders rows account, then environment, then service, under the same group rows as the accounts tab', async () => {
    const { table } = await servicesTable()
    const rows = bodyRows(table).map((row) =>
      within(row)
        .getAllByRole('cell')
        .map((cell) => cell.textContent),
    )
    expect(rows.map((cells) => (cells.length === 1 ? cells[0] : `${cells[0]} @ ${cells[1]}`))).toEqual([
      '111111111111 · demo-dev · 3 environments',
      'backend-api @ hetzner-01',
      'billing @ hetzner-01',
      'backend-api @ hetzner-02',
      'billing @ hetzner-02',
      'backend-api @ hetzner-03',
      '222222222222 · Not connected · 1 environment',
      'backend-api @ preprod-01',
      'billing @ preprod-01',
      '333333333333 · demo-prod · 1 environment',
      'backend-api @ prod-01',
      'billing @ prod-01',
    ])
  })

  it('shows short ECS and ECR text with the full value in the title, and none for empty file lists', async () => {
    server.use(
      http.get('/api/v1/inventory', () => {
        const services = inventoryFixture.services.map((service) => ({
          ...service,
          blocks: Object.fromEntries(
            Object.entries(service.blocks).map(([env, block]) => [
              env,
              {
                ...block,
                ecs_service: `arn:aws:ecs:eu-central-1:111111111111:service/cluster/${block.ecs_service}`,
              },
            ]),
          ),
        }))
        return HttpResponse.json({ ...inventoryFixture, services })
      }),
    )
    const { table } = await servicesTable()
    const row = bodyRows(table)[1]!
    const cells = within(row).getAllByRole('cell')
    expect(cells[2]).toHaveTextContent('cluster/backend-api-hetzner-01')
    expect(within(cells[2]!).getByTitle('arn:aws:ecs:eu-central-1:111111111111:service/cluster/backend-api-hetzner-01')).toBeInTheDocument()
    expect(cells[3]).toHaveTextContent(/^backend-api$/)
    expect(within(cells[3]!).getByTitle('111111111111.dkr.ecr.eu-central-1.amazonaws.com/backend-api')).toBeInTheDocument()
    expect(cells[4]).toHaveTextContent('backend-api.env')
    expect(cells[5]).toHaveTextContent('none')
    expect(within(bodyRows(table)[2]!).getAllByRole('cell')[4]).toHaveTextContent('none')
  })

  it('expands a row on click with its details and exactly its block of the service file', async () => {
    const { table, location } = await servicesTable()
    const toggle = toggleFor(table, 'backend-api', 'hetzner-02')
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    await userEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(toggle).toHaveAttribute('aria-controls', expect.stringMatching(/./))
    expect(document.getElementById(toggle.getAttribute('aria-controls')!)).toBeInTheDocument()
    expect(location().search).toContain('service=backend-api')
    expect(location().search).toContain('env=hetzner-02')
    expect(location().search).toContain('tab=services')
    const detail = document.getElementById(toggle.getAttribute('aria-controls')!)!
    expect(within(detail).getByText('backend-api-hetzner-02')).toBeInTheDocument()
    expect(within(detail).getByText('111111111111.dkr.ecr.eu-central-1.amazonaws.com/backend-api')).toBeInTheDocument()
    expect(
      within(detail).getByText(
        'backend-api.env: example-org/env-config-repo/hetzner-02/backend-api/backend-api.env → s3://hetzner-02-config/env/backend-api/backend-api.env',
      ),
    ).toBeInTheDocument()
    expect(within(detail).getByRole('link', { name: 'backend-api' })).toHaveAttribute('href', '/services/backend-api')
    const block = screen.getByRole('region', { name: 'services/backend-api.yaml · hetzner-02' })
    expect(block.textContent).toBe(
      [
        '  hetzner-02:',
        '    ecs_service: backend-api-hetzner-02',
        '    ecr_repository: 111111111111.dkr.ecr.eu-central-1.amazonaws.com/backend-api',
        '    env_files:',
        '      - name: backend-api.env',
        '        source: example-org/env-config-repo/hetzner-02/backend-api/backend-api.env',
        '        destination: s3://hetzner-02-config/env/backend-api/backend-api.env',
      ].join('\n'),
    )
  })

  it('toggles when any cell of the row is clicked, once per click', async () => {
    const { table } = await servicesTable()
    const toggle = toggleFor(table, 'backend-api', 'hetzner-01')
    const environmentCell = toggle.closest('tr')!.querySelectorAll('td')[1]!
    await userEvent.click(environmentCell)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    await userEvent.click(environmentCell)
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    await userEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
  })

  it('does not collapse when the expanded details are clicked', async () => {
    const { table } = await servicesTable()
    const toggle = toggleFor(table, 'backend-api', 'hetzner-01')
    await userEvent.click(toggle)
    await userEvent.click(screen.getByRole('region', { name: 'services/backend-api.yaml · hetzner-01' }))
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
  })

  it('shows TOML files in the details of a service that has them', async () => {
    const { table } = await servicesTable()
    await userEvent.click(toggleFor(table, 'billing', 'prod-01'))
    expect(
      screen.getByText('billing.toml: s3://main-config-bucket/prod-01/billing.toml → s3://prod-01-config/toml/billing.toml'),
    ).toBeInTheDocument()
  })

  it('collapses the open row when another is opened, and when it is clicked again', async () => {
    const { table } = await servicesTable()
    const first = toggleFor(table, 'backend-api', 'hetzner-01')
    const second = toggleFor(table, 'billing', 'prod-01')
    await userEvent.click(first)
    await userEvent.click(second)
    expect(first).toHaveAttribute('aria-expanded', 'false')
    expect(second).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getAllByRole('region')).toHaveLength(1)
    expect(screen.getByRole('region', { name: 'services/billing.yaml · prod-01' })).toBeInTheDocument()
    await userEvent.click(second)
    expect(second).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('region')).not.toBeInTheDocument()
  })

  it('toggles from the keyboard with Enter and Space', async () => {
    const { table } = await servicesTable()
    const toggle = toggleFor(table, 'backend-api', 'hetzner-01')
    toggle.focus()
    await userEvent.keyboard('{Enter}')
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    await userEvent.keyboard(' ')
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
  })

  it('restores the expanded row from ?service= and ?env= on load', async () => {
    const { table } = await servicesTable('/inventory?tab=services&service=billing&env=preprod-01')
    expect(toggleFor(table, 'billing', 'preprod-01')).toHaveAttribute('aria-expanded', 'true')
    expect(toggleFor(table, 'billing', 'hetzner-01')).toHaveAttribute('aria-expanded', 'false')
    expect(screen.getByRole('region', { name: 'services/billing.yaml · preprod-01' })).toBeInTheDocument()
  })

  it('narrows by search and hides groups left without rows', async () => {
    const { table } = await servicesTable()
    await userEvent.type(screen.getByRole('searchbox', { name: 'Find a service' }), 'bill')
    const rows = bodyRows(table).map((row) => within(row).getAllByRole('cell')[0]?.textContent)
    expect(rows).toEqual([
      '111111111111 · demo-dev · 3 environments',
      'billing',
      'billing',
      '222222222222 · Not connected · 1 environment',
      'billing',
      '333333333333 · demo-prod · 1 environment',
      'billing',
    ])
    expect(within(table).queryByRole('button', { name: 'backend-api' })).not.toBeInTheDocument()
  })

  it('hides the group of an account none of whose environments has a service', async () => {
    server.use(
      http.get('/api/v1/inventory', () =>
        HttpResponse.json({
          ...inventoryFixture,
          services: inventoryFixture.services.map((service) => ({
            ...service,
            environments: service.environments.filter((env) => env !== 'preprod-01'),
            blocks: Object.fromEntries(Object.entries(service.blocks).filter(([env]) => env !== 'preprod-01')),
          })),
        }),
      ),
    )
    const { table } = await servicesTable()
    expect(within(table).queryByText(/222222222222/)).not.toBeInTheDocument()
    expect(within(table).getByText(/333333333333/)).toBeInTheDocument()
  })

  it('says no service matches, and what to do, instead of an empty table', async () => {
    await servicesTable()
    await userEvent.type(screen.getByRole('searchbox', { name: 'Find a service' }), 'zzz')
    expect(screen.getByText('No service matches')).toBeInTheDocument()
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
  })

  it('says so when no services are defined', async () => {
    server.use(http.get('/api/v1/inventory', () => HttpResponse.json({ ...inventoryFixture, services: [] })))
    showInventory('/inventory?tab=services')
    expect(await screen.findByText('No services are defined in this commit.')).toBeInTheDocument()
  })

  it('still shows the details, with no file block, when no text is stored for the service file', async () => {
    server.use(
      http.get('/api/v1/inventory', () =>
        HttpResponse.json({
          ...inventoryFixture,
          services: inventoryFixture.services.map((service) => ({ ...service, source: '' })),
        }),
      ),
    )
    const { table } = await servicesTable('/inventory?tab=services&service=backend-api&env=hetzner-01')
    expect(toggleFor(table, 'backend-api', 'hetzner-01')).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByText('ECS service', { selector: 'dt' })).toBeInTheDocument()
    expect(screen.queryByRole('region')).not.toBeInTheDocument()
  })
})

describe('loading and failure', () => {
  it('shows a loading state, then the inventory', async () => {
    delayNext('GET', '/api/v1/inventory', 100)
    showInventory()
    expect(await screen.findByText('Loading')).toBeInTheDocument()
    await environmentsTable()
  })

  it('shows a readable error with a retry when the inventory cannot be loaded', async () => {
    failNext('GET', '/api/v1/inventory', 500, 'internal', 'The inventory could not be read')
    showInventory()
    expect(await screen.findByText('The inventory could not be read')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }))
    await environmentsTable()
  })
})
