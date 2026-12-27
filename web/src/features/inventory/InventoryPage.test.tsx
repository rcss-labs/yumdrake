import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it, vi } from 'vitest'
import type { Inventory, Me } from '../../api/types'
import { AssistantContext, type AssistantApi } from '../assistant/context'
import { S } from '../assistant/strings'
import { assistantStatusFixture } from '../../test/fixtures'
import { renderApp } from '../../test/render'
import {
  connectionsManagerMe,
  delayNext,
  failNext,
  inventoryFixture,
  inventoryManagerMe,
  inventoryViewerMe,
  requests,
  server,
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

// Connects the source (manage_connections) and sees the screen (view_inventory).
const sourceEditorMe: Me = {
  ...connectionsManagerMe,
  grants: [...connectionsManagerMe.grants, ...inventoryViewerMe.grants],
}

function showInventory(route = '/inventory', me: Me = inventoryViewerMe) {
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

  it('filters the environments by label and sorts them inside each account, hiding accounts left empty', async () => {
    const user = userEvent.setup()
    showInventory()
    const table = await environmentsTable()
    const bar = within(screen.getByRole('group', { name: 'Filter and sort' }))
    await user.click(bar.getByRole('button', { name: 'Label' }))
    await user.click(within(screen.getByRole('dialog', { name: 'Label' })).getByRole('checkbox', { name: /^dev/ }))
    await user.keyboard('{Escape}')
    expect(bodyRows(table).map((row) => within(row).getAllByRole('cell')[0]?.textContent)).toEqual([
      '111111111111 · demo-dev · 3 environments',
      'hetzner-01',
      'hetzner-02',
      'hetzner-03',
    ])
    await user.click(within(table).getByRole('button', { name: 'Environment' }))
    await user.click(within(table).getByRole('button', { name: 'Environment' }))
    expect(bodyRows(table).map((row) => within(row).getAllByRole('cell')[0]?.textContent).slice(1)).toEqual(['hetzner-03', 'hetzner-02', 'hetzner-01'])
  })

  it('orders the account groups when sorted by Account', async () => {
    showInventory('/inventory?accounts-sort=account&accounts-dir=desc')
    const table = await environmentsTable()
    const groups = () => bodyRows(table).map((row) => within(row).getAllByRole('cell')[0]?.textContent?.slice(0, 12)).filter((text) => /^\d{12}$/.test(text ?? ''))
    // demo-prod, demo-dev, then the account without a name, which is shown by its id.
    expect(groups()).toEqual(['333333333333', '111111111111', '222222222222'])
  })

  it('keeps an account that has no environments, until a filter is on', async () => {
    const empty = { ...inventoryFixture.accounts[0]!, aws_account: '999999999999', name: 'demo-empty', environments: [] }
    server.use(http.get('/api/v1/inventory', () => HttpResponse.json({ ...inventoryFixture, accounts: [...inventoryFixture.accounts, empty] })))
    const user = userEvent.setup()
    showInventory()
    const table = await environmentsTable()
    expect(within(table).getByText(/demo-empty/)).toBeInTheDocument()
    await user.type(screen.getByRole('searchbox', { name: 'Find an environment' }), 'hetzner')
    expect(within(table).queryByText(/demo-empty/)).not.toBeInTheDocument()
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
    showInventory('/inventory', sourceEditorMe)
    expect(await screen.findByRole('heading', { name: 'No inventory source is set' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Set the inventory source' })).toHaveAttribute('href', '/admin/sources')
  })

  it('shows a rejected first commit and its problems instead of claiming no source is set', async () => {
    server.use(
      http.get('/api/v1/inventory', () =>
        HttpResponse.json({ ...noSourceInventory, rejected: inventoryFixture.rejected }),
      ),
    )
    showInventory('/inventory', sourceEditorMe)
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

describe('who may open the inventory', () => {
  it('shows no access, and requests nothing, to a person without view_inventory', async () => {
    showInventory('/inventory', connectionsManagerMe)
    expect(await screen.findByText('You do not have access')).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Inventory' })).not.toBeInTheDocument()
    expect(requests.filter((request) => request.path.startsWith('/api/v1/inventory'))).toEqual([])
  })

  it('shows manage_inventory, which includes view_inventory, the screen and the Sync button', async () => {
    showInventory('/inventory', inventoryManagerMe)
    await environmentsTable()
    expect(screen.getByRole('button', { name: 'Sync from git' })).toBeInTheDocument()
  })
})

describe('Sync from git', () => {
  it('is hidden from people who only view the inventory, and nothing is posted', async () => {
    showInventory()
    await environmentsTable()
    expect(screen.queryByRole('button', { name: 'Sync from git' })).not.toBeInTheDocument()
    expect(requests.some((request) => request.method === 'POST')).toBe(false)
  })

  it('posts the sync and refreshes the last checked time', async () => {
    showInventory('/inventory', inventoryManagerMe)
    await environmentsTable()
    await userEvent.click(screen.getByRole('button', { name: 'Sync from git' }))
    await waitFor(() => expect(requests.some((r) => r.method === 'POST' && r.path === '/api/v1/inventory/sync')).toBe(true))
    await waitFor(() => expect(requests.filter((r) => r.method === 'GET' && r.path === '/api/v1/inventory')).toHaveLength(2))
  })

  it('shows a loading button while the sync runs', async () => {
    showInventory('/inventory', inventoryManagerMe)
    await environmentsTable()
    delayNext('POST', '/api/v1/inventory/sync', 150)
    await userEvent.click(screen.getByRole('button', { name: 'Sync from git' }))
    expect(screen.getByRole('button', { name: 'Sync from git' })).toBeDisabled()
    await waitFor(() => expect(screen.getByRole('button', { name: 'Sync from git' })).toBeEnabled())
  })

  it('shows the error next to the button when the sync fails', async () => {
    showInventory('/inventory', inventoryManagerMe)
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

/** The rows of one account's group, from its group row to the next one. */
function accountRows(table: HTMLElement, account: string) {
  const rows = bodyRows(table)
  const start = rows.findIndex((row) => row.textContent?.startsWith(account))
  if (start < 0) throw new Error(`no group for ${account}`)
  const rest = rows.slice(start + 1)
  const end = rest.findIndex((row) => within(row).queryAllByRole('cell').length === 1 && row.className.includes('ui-row-group'))
  return end < 0 ? rest : rest.slice(0, end)
}

function rowWithButton(table: HTMLElement, name: string, nth = 0) {
  const row = within(table)
    .getAllByRole('button', { name })
    .map((button) => button.closest('tr')!)
  if (!row[nth]) throw new Error(`no row for ${name}`)
  return row[nth]!
}

/** The service toggle in the first account (111111111111) unless an index picks a later one. */
function serviceToggle(table: HTMLElement, service: string, nth = 0) {
  return within(rowWithButton(table, service, nth)).getByRole('button', { name: service })
}

function envToggle(table: HTMLElement, environment: string) {
  return within(table).getByRole('button', { name: environment })
}

const FIRST_ACCOUNT = '111111111111'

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

  it('shows each service once per account with its environment names, and no environment rows until opened', async () => {
    const { table } = await servicesTable()
    const rows = bodyRows(table).map((row) =>
      within(row)
        .getAllByRole('cell')
        .map((cell) => cell.textContent),
    )
    expect(rows.map((cells) => (cells.length === 1 ? cells[0] : `${cells[0]} @ ${cells[1]}`))).toEqual([
      '111111111111 · demo-dev · 3 environments',
      'backend-api @ hetzner-01 · hetzner-02 · hetzner-03',
      'billing @ hetzner-01 · hetzner-02',
      '222222222222 · Not connected · 1 environment',
      'backend-api @ preprod-01',
      'billing @ preprod-01',
      '333333333333 · demo-prod · 1 environment',
      'backend-api @ prod-01',
      'billing @ prod-01',
    ])
    expect(serviceToggle(table, 'backend-api')).toHaveAttribute('aria-expanded', 'false')
  })

  it('opens a service on click to one row per environment, indented, with short ECS and ECR and the full value in the title', async () => {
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
    const { table, location } = await servicesTable()
    const toggle = serviceToggle(table, 'backend-api')
    await userEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(location().search).toContain('account=111111111111')
    expect(location().search).toContain('service=backend-api')
    expect(location().search).not.toContain('env=')
    const rows = accountRows(table, FIRST_ACCOUNT)
    expect(rows.map((row) => within(row).getAllByRole('cell')[0]?.textContent)).toEqual([
      'backend-api',
      'hetzner-01',
      'hetzner-02',
      'hetzner-03',
      'billing',
    ])
    const cells = within(rows[1]!).getAllByRole('cell')
    expect(cells[0]!.className).toContain('inv-env-cell')
    expect(cells[2]).toHaveTextContent('cluster/backend-api-hetzner-01')
    expect(within(cells[2]!).getByTitle('arn:aws:ecs:eu-central-1:111111111111:service/cluster/backend-api-hetzner-01')).toBeInTheDocument()
    expect(cells[3]).toHaveTextContent(/^backend-api$/)
    expect(within(cells[3]!).getByTitle('111111111111.dkr.ecr.eu-central-1.amazonaws.com/backend-api')).toBeInTheDocument()
    expect(cells[4]).toHaveTextContent('backend-api.env')
    expect(cells[5]).toHaveTextContent('none')
    expect(screen.queryByRole('region')).not.toBeInTheDocument()
  })

  it('opens an environment on click with its details and exactly its block of the service file', async () => {
    const { table, location } = await servicesTable()
    await userEvent.click(serviceToggle(table, 'backend-api'))
    const toggle = envToggle(table, 'hetzner-02')
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    await userEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(location().search).toContain('env=hetzner-02')
    const detail = document.getElementById(toggle.getAttribute('aria-controls')!)!
    expect(detail).toBeInTheDocument()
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

  it('toggles when any cell of a service or environment row is clicked, once per click', async () => {
    const { table } = await servicesTable()
    const toggle = serviceToggle(table, 'backend-api')
    const environmentsCell = toggle.closest('tr')!.querySelectorAll('td')[1]!
    await userEvent.click(environmentsCell)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    await userEvent.click(environmentsCell)
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    await userEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')

    const env = envToggle(table, 'hetzner-01')
    const ecsCell = env.closest('tr')!.querySelectorAll('td')[2]!
    await userEvent.click(ecsCell)
    expect(env).toHaveAttribute('aria-expanded', 'true')
    await userEvent.click(ecsCell)
    expect(env).toHaveAttribute('aria-expanded', 'false')
    await userEvent.click(env)
    expect(env).toHaveAttribute('aria-expanded', 'true')
  })

  it('does not collapse when the expanded details are clicked', async () => {
    const { table } = await servicesTable()
    const service = serviceToggle(table, 'backend-api')
    await userEvent.click(service)
    const env = envToggle(table, 'hetzner-01')
    await userEvent.click(env)
    await userEvent.click(screen.getByRole('region', { name: 'services/backend-api.yaml · hetzner-01' }))
    expect(env).toHaveAttribute('aria-expanded', 'true')
    expect(service).toHaveAttribute('aria-expanded', 'true')
  })

  it('shows TOML files in the details of an environment that has them', async () => {
    const { table } = await servicesTable()
    await userEvent.click(serviceToggle(table, 'billing', 2))
    await userEvent.click(envToggle(table, 'prod-01'))
    expect(
      screen.getByText('billing.toml: s3://main-config-bucket/prod-01/billing.toml → s3://prod-01-config/toml/billing.toml'),
    ).toBeInTheDocument()
    expect(screen.getByRole('region', { name: 'services/billing.yaml · prod-01' })).toBeInTheDocument()
  })

  it('keeps one service open at a time, and closing a service closes its environment', async () => {
    const { table, location } = await servicesTable()
    const first = serviceToggle(table, 'backend-api')
    const second = serviceToggle(table, 'billing')
    await userEvent.click(first)
    await userEvent.click(envToggle(table, 'hetzner-01'))
    await userEvent.click(second)
    expect(first).toHaveAttribute('aria-expanded', 'false')
    expect(second).toHaveAttribute('aria-expanded', 'true')
    expect(screen.queryByRole('region')).not.toBeInTheDocument()
    expect(location().search).not.toContain('env=')
    await userEvent.click(envToggle(table, 'hetzner-02'))
    expect(screen.getAllByRole('region')).toHaveLength(1)
    await userEvent.click(second)
    expect(second).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('region')).not.toBeInTheDocument()
    expect(location().search).not.toContain('service=')
    expect(location().search).not.toContain('account=')
  })

  it('opens one environment at a time within a service', async () => {
    const { table } = await servicesTable()
    await userEvent.click(serviceToggle(table, 'backend-api'))
    await userEvent.click(envToggle(table, 'hetzner-01'))
    await userEvent.click(envToggle(table, 'hetzner-02'))
    expect(envToggle(table, 'hetzner-01')).toHaveAttribute('aria-expanded', 'false')
    expect(envToggle(table, 'hetzner-02')).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getAllByRole('region')).toHaveLength(1)
  })

  it('links the service toggle to its environment rows', async () => {
    const { table } = await servicesTable()
    const toggle = serviceToggle(table, 'backend-api')
    await userEvent.click(toggle)
    const ids = toggle.getAttribute('aria-controls')!.split(' ')
    expect(ids).toHaveLength(3)
    ids.forEach((id) => expect(document.getElementById(id)).toBeInTheDocument())
  })

  it('toggles from the keyboard with Enter and Space', async () => {
    const { table } = await servicesTable()
    const toggle = serviceToggle(table, 'backend-api')
    toggle.focus()
    await userEvent.keyboard('{Enter}')
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    await userEvent.keyboard(' ')
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
  })

  it('restores the open service and environment from ?account=, ?service= and ?env= on load', async () => {
    const { table } = await servicesTable('/inventory?tab=services&account=222222222222&service=billing&env=preprod-01')
    expect(serviceToggle(table, 'billing', 1)).toHaveAttribute('aria-expanded', 'true')
    expect(serviceToggle(table, 'billing', 0)).toHaveAttribute('aria-expanded', 'false')
    expect(envToggle(table, 'preprod-01')).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByRole('region', { name: 'services/billing.yaml · preprod-01' })).toBeInTheDocument()
  })

  it('opens only the service when the link has no env', async () => {
    const { table } = await servicesTable('/inventory?tab=services&account=333333333333&service=billing')
    expect(serviceToggle(table, 'billing', 2)).toHaveAttribute('aria-expanded', 'true')
    expect(envToggle(table, 'prod-01')).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('region')).not.toBeInTheDocument()
  })

  it('opens the account that holds the environment for an old ?service=&env= link without an account', async () => {
    const { table } = await servicesTable('/inventory?tab=services&service=billing&env=preprod-01')
    expect(serviceToggle(table, 'billing', 1)).toHaveAttribute('aria-expanded', 'true')
    expect(serviceToggle(table, 'billing', 0)).toHaveAttribute('aria-expanded', 'false')
    expect(envToggle(table, 'preprod-01')).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByRole('region', { name: 'services/billing.yaml · preprod-01' })).toBeInTheDocument()
  })

  it('narrows by search and hides groups left without services', async () => {
    const { table } = await servicesTable()
    await userEvent.type(screen.getByRole('searchbox', { name: 'Find a service' }), 'bill')
    const rows = bodyRows(table).map((row) => within(row).getAllByRole('cell')[0]?.textContent)
    expect(rows).toEqual([
      '111111111111 · demo-dev · 3 environments',
      'billing',
      '222222222222 · Not connected · 1 environment',
      'billing',
      '333333333333 · demo-prod · 1 environment',
      'billing',
    ])
    expect(within(table).queryByRole('button', { name: 'backend-api' })).not.toBeInTheDocument()
  })

  it('filters the services by environment from the bar', async () => {
    const user = userEvent.setup()
    const { table } = await servicesTable()
    const bar = within(screen.getByRole('group', { name: 'Filter and sort' }))
    await user.click(bar.getByRole('button', { name: 'Environment' }))
    await user.click(within(screen.getByRole('dialog', { name: 'Environment' })).getByRole('checkbox', { name: /^hetzner-03/ }))
    await user.keyboard('{Escape}')
    const rows = bodyRows(table).map((row) => within(row).getAllByRole('cell')[0]?.textContent)
    expect(rows).toEqual(['111111111111 · demo-dev · 3 environments', 'backend-api'])
  })

  it('orders the account groups when sorted by Account', async () => {
    const { table } = await servicesTable('/inventory?tab=services&services-sort=account&services-dir=desc')
    const groups = bodyRows(table)
      .map((row) => within(row).getAllByRole('cell')[0]?.textContent?.slice(0, 12))
      .filter((text) => /^\d{12}$/.test(text ?? ''))
    expect(groups).toEqual(['333333333333', '111111111111', '222222222222'])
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
    const { table } = await servicesTable('/inventory?tab=services&account=111111111111&service=backend-api&env=hetzner-01')
    expect(envToggle(table, 'hetzner-01')).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByText('ECS service', { selector: 'dt' })).toBeInTheDocument()
    expect(screen.queryByRole('region')).not.toBeInTheDocument()
  })
})

describe('the services tab for a service without an ECS service', () => {
  it('shows none in the ECS columns and, when opened, its vars and no ECS rows', async () => {
    server.use(
      http.get('/api/v1/inventory', () => {
        const services = inventoryFixture.services.map((service) =>
          service.name !== 'backend-api'
            ? service
            : {
                ...service,
                blocks: {
                  ...service.blocks,
                  'hetzner-02': {
                    ...service.blocks['hetzner-02']!,
                    ecs_service: '',
                    ecr_repository: '',
                    vars: { SITE_BUCKET: 'site-bucket' },
                    tomls: [{ name: 'site.toml', source: 'cfg/site.toml', destination: 's3://x/site.toml', line: 9, source_account: '555566667777' }],
                  },
                },
              },
        )
        return HttpResponse.json({ ...inventoryFixture, services })
      }),
    )
    const { table } = await servicesTable()
    await userEvent.click(serviceToggle(table, 'backend-api'))
    const toggle = envToggle(table, 'hetzner-02')
    const cells = within(toggle.closest('tr')!).getAllByRole('cell')
    expect(cells[2]).toHaveTextContent('none')
    expect(cells[3]).toHaveTextContent('none')
    await userEvent.click(toggle)
    const detail = document.getElementById(toggle.getAttribute('aria-controls')!)!
    expect(within(detail).getByText('SITE_BUCKET = site-bucket')).toBeInTheDocument()
    expect(within(detail).getByText(/read with account 555566667777/)).toBeInTheDocument()
    expect(within(detail).queryByText('ECR repository')).not.toBeInTheDocument()
  })
})

describe('the services tab for a service with only EC2 instances', () => {
  it('says which instances the environment selects instead of saying it has no ECS service', async () => {
    server.use(
      http.get('/api/v1/inventory', () => {
        const services = inventoryFixture.services.map((service) =>
          service.name !== 'backend-api'
            ? service
            : {
                ...service,
                blocks: {
                  ...service.blocks,
                  'hetzner-02': {
                    ...service.blocks['hetzner-02']!,
                    ecs_service: '',
                    ecr_repository: '',
                    ec2: { region: 'eu-central-1', tags: { Role: 'jumphost', Env: 'dev-02' }, line: 6 },
                  },
                },
              },
        )
        return HttpResponse.json({ ...inventoryFixture, services })
      }),
    )
    const { table } = await servicesTable()
    await userEvent.click(serviceToggle(table, 'backend-api'))
    const toggle = envToggle(table, 'hetzner-02')
    await userEvent.click(toggle)
    const detail = document.getElementById(toggle.getAttribute('aria-controls')!)!
    expect(within(detail).getByText('EC2 instances with tags Role=jumphost, Env=dev-02 in eu-central-1')).toBeInTheDocument()
    expect(within(detail).queryByText(/this service has no ECS service/)).not.toBeInTheDocument()
  })
})

describe('the services tab for a service with an RDS block', () => {
  it('says which databases the environment selects instead of saying it has no ECS service', async () => {
    server.use(
      http.get('/api/v1/inventory', () => {
        const services = inventoryFixture.services.map((service) =>
          service.name !== 'backend-api'
            ? service
            : {
                ...service,
                blocks: {
                  ...service.blocks,
                  'hetzner-02': {
                    ...service.blocks['hetzner-02']!,
                    ecs_service: '',
                    ecr_repository: '',
                    rds: { region: 'eu-central-1', tags: { Role: 'orders-db' }, line: 6 },
                  },
                },
              },
        )
        return HttpResponse.json({ ...inventoryFixture, services })
      }),
    )
    const { table } = await servicesTable()
    await userEvent.click(serviceToggle(table, 'backend-api'))
    const toggle = envToggle(table, 'hetzner-02')
    await userEvent.click(toggle)
    const detail = document.getElementById(toggle.getAttribute('aria-controls')!)!
    expect(within(detail).getByText('RDS databases')).toBeInTheDocument()
    expect(within(detail).getByText('RDS databases with tags Role=orders-db in eu-central-1')).toBeInTheDocument()
    expect(within(detail).queryByText(/this service has no ECS service/)).not.toBeInTheDocument()
  })
})

describe('a service with a lambda block', () => {
  it('shows the function and its region, and does not say the service has no ECS service', async () => {
    server.use(
      http.get('/api/v1/inventory', () => {
        const services = inventoryFixture.services.map((service) =>
          service.name !== 'backend-api'
            ? service
            : {
                ...service,
                blocks: {
                  ...service.blocks,
                  'hetzner-02': { ...service.blocks['hetzner-02']!, ecs_service: '', ecr_repository: '', lambda: { function: 'orders-handler-dev', region: 'eu-west-1', line: 6 } },
                },
              },
        )
        return HttpResponse.json({ ...inventoryFixture, services })
      }),
    )
    const { table } = await servicesTable()
    await userEvent.click(serviceToggle(table, 'backend-api'))
    const toggle = envToggle(table, 'hetzner-02')
    await userEvent.click(toggle)
    const detail = document.getElementById(toggle.getAttribute('aria-controls')!)!
    expect(within(detail).getByText('Lambda function orders-handler-dev in eu-west-1')).toBeInTheDocument()
    expect(within(detail).queryByText(/this service has no ECS service/)).not.toBeInTheDocument()
  })
})

describe('a service with a lambda block naming several functions', () => {
  it('lists every function and the region they share', async () => {
    server.use(
      http.get('/api/v1/inventory', () => {
        const services = inventoryFixture.services.map((service) =>
          service.name !== 'backend-api'
            ? service
            : {
                ...service,
                blocks: {
                  ...service.blocks,
                  'hetzner-02': {
                    ...service.blocks['hetzner-02']!,
                    ecs_service: '',
                    ecr_repository: '',
                    lambda: { functions: ['orders-handler-dev', 'billing-handler-dev'], region: 'eu-west-1', line: 6 },
                  },
                },
              },
        )
        return HttpResponse.json({ ...inventoryFixture, services })
      }),
    )
    const { table } = await servicesTable()
    await userEvent.click(serviceToggle(table, 'backend-api'))
    const toggle = envToggle(table, 'hetzner-02')
    await userEvent.click(toggle)
    const detail = document.getElementById(toggle.getAttribute('aria-controls')!)!
    expect(within(detail).getByText('Lambda functions orders-handler-dev, billing-handler-dev in eu-west-1')).toBeInTheDocument()
  })
})

describe('a service with a health block', () => {
  it('shows the health address in the environment detail, with 200 when the block names no status', async () => {
    server.use(
      http.get('/api/v1/inventory', () => {
        const services = inventoryFixture.services.map((service) =>
          service.name !== 'backend-api'
            ? service
            : {
                ...service,
                blocks: {
                  ...service.blocks,
                  'hetzner-02': { ...service.blocks['hetzner-02']!, health: { url: 'https://api.dev-02.example.com/health', line: 9 } },
                },
              },
        )
        return HttpResponse.json({ ...inventoryFixture, services })
      }),
    )
    const { table } = await servicesTable()
    await userEvent.click(serviceToggle(table, 'backend-api'))
    const toggle = envToggle(table, 'hetzner-02')
    await userEvent.click(toggle)
    const detail = document.getElementById(toggle.getAttribute('aria-controls')!)!
    expect(within(detail).getByText('Health address https://api.dev-02.example.com/health must answer 200')).toBeInTheDocument()
  })
})

describe('the assistant on a failed sync', () => {
  const failedSync: Inventory = {
    ...inventoryFixture,
    sync_error: 'GitHub could not be reached',
    sync_error_at: '2026-11-27T09:00:00Z',
  }

  function assistantVisible(open = vi.fn(), featuresOff: string[] = []): AssistantApi {
    const status = featuresOff.length > 0 ? { ...assistantStatusFixture, features_off: featuresOff } : undefined
    return { status, visible: true, open, setPage: () => {}, focus: null, setFocus: () => {} }
  }

  function showWithAssistant(assistant: AssistantApi, me: Me = inventoryViewerMe) {
    return renderApp(
      <AssistantContext.Provider value={assistant}>
        <InventoryPage />
      </AssistantContext.Provider>,
      { route: '/inventory', me },
    )
  }

  it('draws nothing when the assistant is not visible', async () => {
    server.use(http.get('/api/v1/inventory', () => HttpResponse.json(failedSync)))
    showInventory()
    expect(await screen.findByText('GitHub could not be reached')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: S.explainSync })).not.toBeInTheDocument()
  })

  it('no button without a sync error', async () => {
    showWithAssistant(assistantVisible())
    await environmentsTable()
    expect(screen.queryByRole('button', { name: S.explainSync })).not.toBeInTheDocument()
  })

  it('no button when an admin turned off explain_sync', async () => {
    server.use(http.get('/api/v1/inventory', () => HttpResponse.json(failedSync)))
    showWithAssistant(assistantVisible(vi.fn(), ['explain_sync']))
    expect(await screen.findByText('GitHub could not be reached')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: S.explainSync })).not.toBeInTheDocument()
  })

  it('the button opens explain_sync', async () => {
    server.use(http.get('/api/v1/inventory', () => HttpResponse.json(failedSync)))
    const open = vi.fn()
    showWithAssistant(assistantVisible(open))
    await userEvent.click(await screen.findByRole('button', { name: S.explainSync }))
    expect(open).toHaveBeenCalledWith({ task: 'explain_sync', context: { page: 'inventory' } })
  })

  it('no button for a person without view_inventory', async () => {
    server.use(http.get('/api/v1/inventory', () => HttpResponse.json(failedSync)))
    showWithAssistant(assistantVisible(), connectionsManagerMe)
    expect(await screen.findByText('You do not have access')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: S.explainSync })).not.toBeInTheDocument()
  })
})
