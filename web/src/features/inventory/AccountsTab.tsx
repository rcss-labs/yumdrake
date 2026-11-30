import type { AccountSummary, EnvironmentSummary, Inventory } from '../../api/types'
import { Card, CodeBlock, DataTable, Tag } from '../../ui'
import type { DataColumn } from '../../ui'

// One table holds every account: a group row per account, then its environments.
type Row =
  | { kind: 'group'; account: AccountSummary }
  | { kind: 'environment'; environment: EnvironmentSummary; services: string[] }

const SEPARATOR = ' · '

function groupText(account: AccountSummary) {
  const count = account.environments.length
  return (
    <span className="inv-group">
      <span className="mono inv-strong">{account.aws_account}</span>
      {SEPARATOR}
      {account.name ?? <span className="inv-muted">Not connected</span>}
      {SEPARATOR}
      <span className="inv-muted">
        {count} {count === 1 ? 'environment' : 'environments'}
      </span>
    </span>
  )
}

const columns: DataColumn<Row>[] = [
  {
    key: 'environment',
    header: 'Environment',
    render: (row) =>
      row.kind === 'group' ? groupText(row.account) : <span className="mono inv-strong">{row.environment.name}</span>,
  },
  { key: 'label', header: 'Label', render: (row) => row.kind === 'environment' && <Tag>{row.environment.label}</Tag> },
  {
    key: 'config_fallback',
    header: 'Config fallback',
    render: (row) => row.kind === 'environment' && (row.environment.config_fallback ? 'on' : 'off'),
  },
  {
    key: 'services',
    header: 'Services',
    render: (row) =>
      row.kind === 'environment' &&
      (row.services.length === 0 ? <span className="inv-muted">none</span> : row.services.join(SEPARATOR)),
  },
]

export function AccountsTab({ inventory }: { inventory: Inventory }) {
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

  const rows: Row[] = inventory.accounts.flatMap((account) => [
    { kind: 'group' as const, account },
    ...account.environments.flatMap((name) => {
      const environment = byName.get(name)
      return environment ? [{ kind: 'environment' as const, environment, services: servicesIn(name) }] : []
    }),
  ])

  return (
    <div className="inv-accounts">
      <Card flush>
        <DataTable
          label="Environments by account"
          columns={columns}
          rows={rows}
          rowKey={(row) => (row.kind === 'group' ? `account:${row.account.aws_account}` : `env:${row.environment.name}`)}
          rowKind={(row) => (row.kind === 'group' ? 'group' : undefined)}
          minWidth={520}
          empty={<p className="inv-empty">No environments are defined for this account.</p>}
        />
      </Card>
      {inventory.source !== '' && <CodeBlock label="accounts.yaml">{inventory.source}</CodeBlock>}
    </div>
  )
}
