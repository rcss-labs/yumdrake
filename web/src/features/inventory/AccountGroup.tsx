import type { AccountSummary } from '../../api/types'
import type { ListSort } from '../../ui'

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

/** The accounts in the order their groups are laid out: the inventory's own, unless the list is sorted by Account. */
export function orderAccounts<Account extends AccountSummary>(accounts: readonly Account[], sort: ListSort): Account[] {
  if (sort.key !== 'account') return [...accounts]
  const sign = sort.direction === 'asc' ? 1 : -1
  const name = (account: Account) => account.name ?? account.aws_account
  return [...accounts].sort((a, b) => sign * name(a).localeCompare(name(b), undefined, { sensitivity: 'base', numeric: true }))
}
