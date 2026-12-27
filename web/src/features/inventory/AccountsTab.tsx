import type { AccountSummary, EnvironmentSummary, Inventory } from '../../api/types'
import { Card, CodeBlock, DataTable, FilterBar, Tag, useListView } from '../../ui'
import type { DataColumn, ListField } from '../../ui'
import { AccountGroup, orderAccounts, SEPARATOR } from './AccountGroup'

// One table holds every account: a group row per account, then its environments.
type Row =
  | { kind: 'group'; account: AccountSummary }
  | { kind: 'environment'; environment: EnvironmentSummary; services: string[] }

/** An environment with the account that owns it, and its place in the inventory file. */
interface EnvironmentRow {
  account: AccountSummary
  environment: EnvironmentSummary
  services: string[]
  position: number
}

const accountName = (account: AccountSummary) => account.name ?? account.aws_account

const fields: ListField<EnvironmentRow>[] = [
  { key: 'position', label: 'As in git', kind: 'order', sort: (row) => row.position },
  { key: 'name', label: 'Environment', sort: (row) => row.environment.name },
  { key: 'label', label: 'Label', values: (row) => row.environment.label, sort: (row) => row.environment.label },
  { key: 'account', label: 'Account', values: (row) => accountName(row.account), sort: (row) => accountName(row.account) },
  {
    key: 'fallback',
    label: 'Config fallback',
    values: (row) => (row.environment.config_fallback ? 'on' : 'off'),
    valueLabel: (value) => `Fallback ${value}`,
    sort: (row) => (row.environment.config_fallback ? 'on' : 'off'),
  },
  {
    key: 'service',
    label: 'Service',
    values: (row) => row.services,
    empty: 'No services',
  },
  { key: 'servicecount', label: 'Number of services', kind: 'number', sort: (row) => row.services.length },
]

const columns: DataColumn<Row>[] = [
  {
    key: 'environment',
    sortKey: 'name',
    header: 'Environment',
    render: (row) =>
      row.kind === 'group' ? <AccountGroup account={row.account} /> : <span className="mono inv-strong">{row.environment.name}</span>,
  },
  { key: 'label', sortKey: 'label', header: 'Label', render: (row) => row.kind === 'environment' && <Tag>{row.environment.label}</Tag> },
  {
    key: 'config_fallback',
    sortKey: 'fallback',
    header: 'Config fallback',
    render: (row) => row.kind === 'environment' && (row.environment.config_fallback ? 'on' : 'off'),
  },
  {
    key: 'services',
    sortKey: 'servicecount',
    header: 'Services',
    render: (row) =>
      row.kind === 'environment' &&
      (row.services.length === 0 ? <span className="inv-muted">none</span> : row.services.join(SEPARATOR)),
  },
]

export function AccountsTab({ inventory }: { inventory: Inventory }) {
  const list = useListView({
    fields,
    defaultSort: { key: 'position', direction: 'asc' },
    prefix: 'accounts-',
    text: (row) => `${row.environment.name} ${row.services.join(' ')}`,
  })
  const byName = new Map(inventory.environments.map((environment) => [environment.name, environment]))
  const servicesIn = (environment: string) =>
    inventory.services.filter((service) => service.environments.includes(environment)).map((service) => service.name)

  if (inventory.accounts.length === 0) {
    return (
      <Card flush>
        <p className="inv-empty">No AWS accounts are defined in this commit.</p>
      </Card>
    )
  }

  const environmentRows: EnvironmentRow[] = inventory.accounts.flatMap((account) =>
    account.environments.flatMap((name) => {
      const environment = byName.get(name)
      return environment ? [{ account, environment, services: servicesIn(name), position: 0 }] : []
    }),
  )
  environmentRows.forEach((row, position) => {
    row.position = position
  })
  // Filter and sort every environment, then lay the result out under its account: accounts keep their order, and a filter hides an account without a match.
  const shown = list.apply(environmentRows)
  const rows: Row[] = orderAccounts(inventory.accounts, list.view.sort).flatMap((account) => {
    const own = shown.filter((row) => row.account === account)
    return own.length === 0 && list.filtered
      ? []
      : [{ kind: 'group' as const, account }, ...own.map((row) => ({ kind: 'environment' as const, environment: row.environment, services: row.services }))]
  })

  return (
    <div className="inv-accounts">
      <Card flush>
        <div className="inv-bar">
          <FilterBar list={list} rows={environmentRows} shown={shown.length} noun={['environment', 'environments']} searchLabel="Find an environment" />
        </div>
        <DataTable
          sorting={list.sorting}
          label="Environments by account"
          columns={columns}
          rows={rows}
          rowKey={(row) => (row.kind === 'group' ? `account:${row.account.aws_account}` : `env:${row.environment.name}`)}
          rowKind={(row) => (row.kind === 'group' ? 'group' : undefined)}
          minWidth={520}
          empty={<p className="inv-empty">{list.filtered ? 'No environment matches the filters.' : 'No environments are defined for this account.'}</p>}
        />
      </Card>
      {inventory.source !== '' && <CodeBlock label="accounts.yaml">{inventory.source}</CodeBlock>}
    </div>
  )
}
