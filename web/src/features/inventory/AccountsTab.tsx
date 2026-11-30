import type { AccountSummary, EnvironmentSummary, Inventory } from '../../api/types'
import { Card, CodeBlock, DataTable, Tag } from '../../ui'
import type { DataColumn } from '../../ui'

function AccountCard({
  account,
  environments,
  serviceCount,
}: {
  account: AccountSummary
  environments: EnvironmentSummary[]
  serviceCount: (environment: string) => number
}) {
  const headingId = `inventory-account-${account.aws_account}`
  const count = environments.length

  const columns: DataColumn<EnvironmentSummary>[] = [
    // Fixed widths (inventory.css) keep the columns aligned across every account's table.
    { key: 'name', header: 'Environment', className: 'inv-col-env', render: (row) => <span className="mono inv-strong">{row.name}</span> },
    { key: 'label', header: 'Label', className: 'inv-col-label', render: (row) => <Tag>{row.label}</Tag> },
    {
      key: 'config_fallback',
      header: 'Config fallback',
      className: 'inv-col-fallback',
      render: (row) => `Config fallback: ${row.config_fallback ? 'on' : 'off'}`,
    },
    { key: 'services', header: 'Services set up', className: 'num inv-col-services', render: (row) => serviceCount(row.name) },
  ]

  return (
    <section aria-labelledby={headingId}>
      <Card flush>
        <header className="inv-account-head">
          <h2 id={headingId} className="inv-account-title">
            <span className="mono">{account.aws_account}</span> · {account.name ?? <span className="inv-muted">Not connected</span>}
          </h2>
          <span className="inv-account-count">
            {count} {count === 1 ? 'environment' : 'environments'}
          </span>
        </header>
        <DataTable
          label={`Environments in ${account.aws_account}`}
          columns={columns}
          rows={environments}
          rowKey={(row) => row.name}
          minWidth={420}
          empty={<p className="inv-empty">No environments are defined for this account.</p>}
        />
      </Card>
    </section>
  )
}

export function AccountsTab({ inventory }: { inventory: Inventory }) {
  const serviceCount = (environment: string) =>
    inventory.services.filter((service) => service.environments.includes(environment)).length
  const byName = new Map(inventory.environments.map((environment) => [environment.name, environment]))

  if (inventory.accounts.length === 0) {
    return (
      <Card flush>
        <p className="inv-empty">No AWS accounts are defined in this commit.</p>
      </Card>
    )
  }

  return (
    <div className="inv-accounts">
      {inventory.accounts.map((account) => (
        <AccountCard
          key={account.aws_account}
          account={account}
          environments={account.environments.flatMap((name) => byName.get(name) ?? [])}
          serviceCount={serviceCount}
        />
      ))}
      {inventory.source !== '' && <CodeBlock label="accounts.yaml">{inventory.source}</CodeBlock>}
    </div>
  )
}
