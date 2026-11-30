import { useState } from 'react'
import { errorMessage } from '../../api/client'
import { useMe } from '../../auth/session'
import type { AdminToken } from '../../api/types'
import { Button, Card, ConfirmDialog, DataTable, EmptyState, ErrorState, Loading, Note, SearchBox, Tag, Time, type DataColumn } from '../../ui'
import { useAdminTokens, useRevokeAnyToken } from './tokensQueries'
import './admintokens.css'

function matches(token: AdminToken, query: string): boolean {
  const needle = query.trim().toLowerCase()
  if (needle === '') {
    return true
  }
  return [token.name, token.owner.name, token.owner.email].some((value) => value.toLowerCase().includes(needle))
}

export function TokensSection() {
  const me = useMe()
  const tokens = useAdminTokens()
  const revoke = useRevokeAnyToken()
  const [query, setQuery] = useState('')
  const [confirming, setConfirming] = useState<AdminToken | null>(null)

  if (tokens.isPending) {
    return <Loading />
  }
  if (tokens.isError) {
    return <ErrorState error={tokens.error} onRetry={() => void tokens.refetch()} />
  }

  const all = tokens.data.tokens
  const rows = all.filter((token) => matches(token, query))

  const columns: DataColumn<AdminToken>[] = [
    {
      key: 'owner',
      header: 'Owner',
      render: (token) => (
        <div className="admin-tokens-owner">
          <span className="admin-tokens-owner-name">
            {token.owner.name}
            {token.owner.source === 'service' && <Tag>service</Tag>}
          </span>
          <span className="admin-tokens-muted">{token.owner.email}</span>
        </div>
      ),
    },
    { key: 'name', header: 'Token name', render: (token) => <span className="mono">{token.name}</span> },
    { key: 'created', header: 'Created', render: (token) => <Time iso={token.created_at} className="admin-tokens-nowrap" /> },
    { key: 'used', header: 'Last used', render: (token) => <Time iso={token.last_used_at} className="admin-tokens-nowrap" /> },
    {
      key: 'expires',
      header: 'Expires',
      render: (token) => (
        <span className="admin-tokens-expires">
          <Time iso={token.expires_at} fallback="does not expire" className="admin-tokens-nowrap" />
          {token.expired && <Tag>expired</Tag>}
        </span>
      ),
    },
    {
      key: 'actions',
      header: <span className="ui-visually-hidden">Actions</span>,
      // Only an administrator may revoke an administrator's token; the server refuses anyone else.
      render: (token) =>
        me.admin || !token.owner.admin ? (
          <Button size="sm" variant="danger" aria-label={`Revoke ${token.name} of ${token.owner.name}`} onClick={() => setConfirming(token)}>
            Revoke
          </Button>
        ) : null,
    },
  ]

  const confirmRevoke = () => {
    if (confirming === null) {
      return
    }
    const id = confirming.id
    setConfirming(null)
    revoke.mutate(id)
  }

  return (
    <div className="admin-tokens">
      {all.length > 0 && <SearchBox label="Search tokens" value={query} onChange={setQuery} />}
      {revoke.isError && <Note tone="error">{errorMessage(revoke.error)}</Note>}
      <Card flush>
        <DataTable
          label="CLI tokens"
          columns={columns}
          rows={rows}
          rowKey={(token) => token.id}
          minWidth={880}
          empty={<EmptyState title={all.length === 0 ? 'No active tokens.' : 'No tokens match.'} />}
        />
      </Card>
      <ConfirmDialog
        open={confirming !== null}
        title={`Revoke ${confirming?.name ?? ''} of ${confirming?.owner.name ?? ''}?`}
        body="Anything using it stops working straight away."
        confirmLabel="Revoke token"
        danger
        onConfirm={confirmRevoke}
        onCancel={() => setConfirming(null)}
      />
    </div>
  )
}
