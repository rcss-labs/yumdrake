import { useState, type FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import { useMe } from '../../auth/session'
import type { AdminToken, CreatedToken, TokenPermissions as Permissions } from '../../api/types'
import { Button, Card, ConfirmDialog, DataTable, EmptyState, ErrorState, Field, Loading, Note, SearchBox, Select, Tag, TextInput, Time, type DataColumn } from '../../ui'
import { TokenPermissions } from '../tokens/TokenPermissions'
import { TokenPermissionsEditor } from '../tokens/TokenPermissionsEditor'
import { defaultPermissions, grantOptions, summarizeToken } from '../tokens/permissionChoices'
import { permissionsToSend } from '../tokens/permissionGroups'
import { useFolderChoices } from './groupsQueries'
import { useAdminTokens, useCreateServiceToken, useRevokeAnyToken, useUpdateAnyTokenPermissions } from './tokensQueries'
import { useUsers } from './usersQueries'
import './admintokens.css'

function matches(token: AdminToken, query: string): boolean {
  const needle = query.trim().toLowerCase()
  if (needle === '') {
    return true
  }
  return [token.name, token.owner.name, token.owner.email].some((value) => value.toLowerCase().includes(needle))
}

const LIFETIMES = [
  { days: 30, label: '30 days' },
  { days: 90, label: '90 days' },
  { days: 180, label: '180 days' },
  { days: 365, label: '365 days' },
]

// The plaintext lives only in this component's state: it is never cached, stored or put in a URL.
function CreateServiceTokenForm() {
  const users = useUsers()
  const create = useCreateServiceToken()
  const folders = useFolderChoices().data?.folders ?? []
  const [userId, setUserId] = useState('')
  const [name, setName] = useState('')
  const [days, setDays] = useState('90')
  const [permissions, setPermissions] = useState<Permissions>(defaultPermissions)
  const [errors, setErrors] = useState<{ account?: string; name?: string }>({})
  const [created, setCreated] = useState<CreatedToken | null>(null)

  const accounts = (users.data?.users ?? []).filter((user) => user.source === 'service' && !user.disabled)
  if (accounts.length === 0) {
    return null
  }

  const submit = (event: FormEvent) => {
    event.preventDefault()
    const found = {
      account: userId === '' ? 'Choose a service account' : undefined,
      name: name.trim() === '' ? 'Enter a name for the token' : undefined,
    }
    setErrors(found)
    if (found.account || found.name) {
      return
    }
    setCreated(null)
    create.mutate(
      { userId: Number(userId), name: name.trim(), ttl_days: Number(days), ...permissionsToSend(permissions) },
      {
        onSuccess: (token) => {
          setCreated(token)
          setName('')
          setPermissions(defaultPermissions())
        },
      },
    )
  }

  return (
    <Card>
      <form className="admin-tokens-form" onSubmit={submit} noValidate aria-label="Create a service account token">
        <h2>Create a service account token</h2>
        <TokenPermissions
          value={permissions}
          onChange={setPermissions}
          options={grantOptions(undefined, true)}
          folders={folders}
          leading={
            <div className="admin-tokens-fields">
              <Field label="Service account" error={errors.account}>
                <Select value={userId} onChange={(event) => setUserId(event.target.value)}>
                  <option value="">Choose an account</option>
                  {accounts.map((account) => (
                    <option key={account.id} value={account.id}>
                      {account.name}
                    </option>
                  ))}
                </Select>
              </Field>
              <Field label="Token name" error={errors.name}>
                <TextInput value={name} onChange={(event) => setName(event.target.value)} autoComplete="off" />
              </Field>
              <Field label="Expires after">
                <Select value={days} onChange={(event) => setDays(event.target.value)}>
                  {LIFETIMES.map((option) => (
                    <option key={option.days} value={option.days}>
                      {option.label}
                    </option>
                  ))}
                </Select>
              </Field>
            </div>
          }
          actions={
            <>
              {create.isError && <Note tone="error">{errorMessage(create.error)}</Note>}
              <Button type="submit" variant="primary" loading={create.isPending}>
                Create token
              </Button>
            </>
          }
        />
        {created && (
          <div className="admin-tokens-new">
            <p>
              Token <strong>{created.name}</strong> was created. This is the only time the token is shown.
            </p>
            <code className="mono admin-tokens-value" data-testid="new-service-token-value">
              {created.plaintext}
            </code>
          </div>
        )}
      </form>
    </Card>
  )
}

export function TokensSection() {
  const me = useMe()
  const tokens = useAdminTokens()
  const revoke = useRevokeAnyToken()
  const update = useUpdateAnyTokenPermissions()
  const folders = useFolderChoices().data?.folders ?? []
  const [editingId, setEditingId] = useState<number | null>(null)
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
    { key: 'permissions', header: 'Permissions', render: (token) => summarizeToken(token, folders) },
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
      render: (token) => (
        <span className="admin-tokens-actions">
          {me.admin && token.owner.source === 'service' && (
            <Button size="sm" aria-label={`Edit permissions of ${token.name} of ${token.owner.name}`} onClick={() => setEditingId(token.id)}>
              Edit permissions
            </Button>
          )}
          {(me.admin || !token.owner.admin) && (
            <Button size="sm" variant="danger" aria-label={`Revoke ${token.name} of ${token.owner.name}`} onClick={() => setConfirming(token)}>
              Revoke
            </Button>
          )}
        </span>
      ),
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

  const editing = all.find((token) => token.id === editingId)

  return (
    <div className="admin-tokens">
      {all.length > 0 && <SearchBox label="Search tokens" value={query} onChange={setQuery} />}
      {revoke.isError && <Note tone="error">{errorMessage(revoke.error)}</Note>}
      {editing && (
        <TokenPermissionsEditor
          key={editing.id}
          token={editing}
          options={grantOptions(me, true)}
          folders={folders}
          saving={update.isPending}
          error={update.error}
          onSave={(permissions) => update.mutate({ id: editing.id, ...permissions }, { onSuccess: () => setEditingId(null) })}
          onCancel={() => {
            update.reset()
            setEditingId(null)
          }}
        />
      )}
      <Card flush>
        <DataTable
          label="CLI tokens"
          columns={columns}
          rows={rows}
          rowKey={(token) => token.id}
          minWidth={1040}
          empty={<EmptyState title={all.length === 0 ? 'No active tokens.' : 'No tokens match.'} />}
        />
      </Card>
      {me.admin && <CreateServiceTokenForm />}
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
