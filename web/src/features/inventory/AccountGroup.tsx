import type { AccountSummary } from '../../api/types'

export const SEPARATOR = ' · '

/** The text of an account's group row: `<id> · <name | Not connected> · N environment(s)`. */
export function AccountGroup({ account }: { account: AccountSummary }) {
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
