import { useState, type FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import type { ApiToken, CreatedToken, TokenPermissions as Permissions } from '../../api/types'
import { useMe } from '../../auth/session'
import { Button, Card, CodeBlock, DataTable, EmptyState, ErrorState, Field, FilterBar, Loading, Note, PageHeader, Select, TextInput, useListView, type DataColumn, type ListField } from '../../ui'
import { useFolderChoices } from '../admin/groupsQueries'
import { TokenPermissions } from './TokenPermissions'
import { TokenPermissionsEditor } from './TokenPermissionsEditor'
import { useCreateToken, useRevokeToken, useTokens, useUpdateTokenPermissions } from './queries'
import { defaultPermissions, grantOptions, summarizeToken } from './permissionChoices'
import { permissionsToSend } from './permissionGroups'
import './tokens.css'

const CLI_USAGE = [
  '$ yumdrake configure',
  'Server URL: https://yumdrake.example.com',
  '',
  '$ yumdrake login',
  'Opening your browser for single sign-on... signed in as you@example.com',
  '',
  '$ yumdrake jobs list --folder Backend',
  'deploy-backend   Backend and microservices',
  'deploy-billing   Billing service only',
  '',
  '$ yumdrake run deploy-backend --env hetzner-01 \\',
  '    --set microservices=1.4.2 --set microservices.billing=1.4.1',
  'Run #1042 started. Follow it with: yumdrake runs watch 1042',
  '',
  '$ yumdrake run deploy-platform --env hetzner-02 \\',
  '    --only backends,mobile --set backends=2.31.0 --set mobile=3.2.1',
  '',
  '$ yumdrake run deploy-billing --env hetzner-01 --set billing=1.4.2',
  '',
  '$ yumdrake versions backend-socket --env prod-01',
  '2.31.0  2.30.4  2.30.3  2.29.0     (ECR, prod account)',
  '',
  '$ yumdrake approvals approve 1041',
  '',
  '$ yumdrake-validate ./yumdrake-config',
  'OK: 5 environments, 33 services, 6 jobs',
].join('\n')

const LIFETIMES = [
  { days: 30, label: '30 days' },
  { days: 90, label: '90 days' },
  { days: 180, label: '180 days' },
  { days: 365, label: '365 days' },
]

function formatDay(iso: string): string {
  const date = new Date(iso)
  return Number.isNaN(date.getTime()) ? iso : date.toLocaleDateString('en-GB', { day: 'numeric', month: 'short', year: 'numeric' })
}

function formatWhen(iso: string): string {
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) {
    return iso
  }
  return date.toLocaleString('en-GB', { day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit' })
}

type CopyState = 'idle' | 'copied' | 'failed'

// The plaintext lives only in this component's state: it is never cached, stored or put in a URL.
function CreateTokenCard() {
  const create = useCreateToken()
  const me = useMe()
  const folders = useFolderChoices().data?.folders ?? []
  const [name, setName] = useState('')
  const [days, setDays] = useState('90')
  const [nameError, setNameError] = useState<string>()
  const [permissions, setPermissions] = useState<Permissions>(defaultPermissions)
  const [created, setCreated] = useState<CreatedToken | null>(null)
  const [copy, setCopy] = useState<CopyState>('idle')

  const submit = (event: FormEvent) => {
    event.preventDefault()
    if (name.trim() === '') {
      setNameError('Enter a name for the token')
      return
    }
    setNameError(undefined)
    setCreated(null)
    setCopy('idle')
    create.mutate(
      { name: name.trim(), ttl_days: Number(days), ...permissionsToSend(permissions) },
      {
        onSuccess: (token) => {
          setCreated(token)
          setName('')
          setPermissions(defaultPermissions())
        },
      },
    )
  }

  const copyValue = async (value: string) => {
    try {
      await navigator.clipboard.writeText(value)
      setCopy('copied')
    } catch {
      setCopy('failed')
    }
  }

  return (
    <Card className="tokens-create">
      <h2>Create token</h2>
      <form onSubmit={submit} noValidate>
        <TokenPermissions
          value={permissions}
          onChange={setPermissions}
          options={grantOptions(me, false)}
          folders={folders}
          leading={
            <div className="tokens-form-row">
              <Field label="Token name" error={nameError}>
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
              <Button type="submit" variant="primary" loading={create.isPending} disabled={name.trim() === ''}>
                Create token
              </Button>
              {name.trim() === '' && <div className="tokens-form-hint">Give the token a name to create it.</div>}
            </>
          }
        />
      </form>
      {create.isError && <Note tone="error">{errorMessage(create.error)}</Note>}
      {created && (
        <div className="tokens-new">
          <p>
            Token <strong>{created.name}</strong> was created.
          </p>
          <p>This is the only time the token is shown</p>
          <div className="tokens-value-row">
            <code className="mono tokens-value" data-testid="new-token-value">
              {created.plaintext}
            </code>
            <Button onClick={() => void copyValue(created.plaintext)}>Copy token</Button>
          </div>
          {copy === 'copied' && <span className="tokens-copy-note">Copied</span>}
          {copy === 'failed' && <span className="tokens-copy-note">Could not copy. Select the value and copy it by hand.</span>}
        </div>
      )}
    </Card>
  )
}

const accessLabels: Record<string, string> = { full: 'Full access', limited: 'Limited' }
const changeLabels: Record<string, string> = { readonly: 'Read only', changes: 'Can make changes' }

const fields: ListField<ApiToken>[] = [
  { key: 'name', label: 'Name', sort: (token) => token.name },
  { key: 'access', label: 'Access', values: (token) => token.access, valueLabel: (value) => accessLabels[value] ?? value, sort: (token) => token.access },
  { key: 'mode', label: 'Changes', values: (token) => (token.read_only ? 'readonly' : 'changes'), valueLabel: (value) => changeLabels[value] ?? value },
  { key: 'created', label: 'Created', kind: 'time', time: (token) => token.created_at, sort: (token) => token.created_at },
  { key: 'used', label: 'Last used', kind: 'time', time: (token) => token.last_used_at, sort: (token) => token.last_used_at },
  { key: 'expires', label: 'Expires', kind: 'due', sort: (token) => token.expires_at },
]

function TokenList() {
  const tokens = useTokens()
  // The server sends the newest token first.
  const list = useListView({ fields, defaultSort: { key: 'created', direction: 'desc' }, text: (token) => token.name })
  const revoke = useRevokeToken()
  const update = useUpdateTokenPermissions()
  const me = useMe()
  const folders = useFolderChoices().data?.folders ?? []
  const [confirming, setConfirming] = useState<ApiToken | null>(null)
  const [editingId, setEditingId] = useState<number | null>(null)

  if (tokens.isPending) {
    return <Loading />
  }
  if (tokens.isError) {
    return <ErrorState error={tokens.error} onRetry={() => void tokens.refetch()} />
  }

  const columns: DataColumn<ApiToken>[] = [
    { key: 'name', sortKey: 'name', header: 'Name', render: (token) => <span className="mono">{token.name}</span> },
    { key: 'permissions', sortKey: 'access', header: 'Permissions', render: (token) => summarizeToken(token, folders) },
    { key: 'created', sortKey: 'created', header: 'Created', render: (token) => <span className="tokens-nowrap">{formatDay(token.created_at)}</span> },
    {
      key: 'used',
      sortKey: 'used',
      header: 'Last used',
      render: (token) => <span className="tokens-nowrap">{token.last_used_at ? formatWhen(token.last_used_at) : 'Never'}</span>,
    },
    { key: 'expires', sortKey: 'expires', header: 'Expires', render: (token) => <span className="tokens-nowrap">{token.expires_at === null ? 'Never' : formatDay(token.expires_at)}</span> },
    {
      key: 'actions',
      header: <span className="ui-visually-hidden">Actions</span>,
      className: 'tokens-actions',
      render: (token) => (
        <>
          <Button size="sm" aria-label={`Edit permissions of ${token.name}`} onClick={() => setEditingId(token.id)}>
            Edit permissions
          </Button>{' '}
          <Button size="sm" variant="danger" aria-label={`Revoke ${token.name}`} onClick={() => setConfirming(token)}>
            Revoke
          </Button>
        </>
      ),
    },
  ]

  const shown = list.apply(tokens.data.tokens)
  const editing = tokens.data.tokens.find((token) => token.id === editingId)

  return (
    <>
      {editing && (
        <TokenPermissionsEditor
          key={editing.id}
          token={editing}
          options={grantOptions(me, false)}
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
      {confirming && (
        <div className="tokens-revoke" role="group" aria-label={`Revoke ${confirming.name}?`}>
          <p>Anything using this token stops working straight away. This cannot be undone.</p>
          <Button onClick={() => setConfirming(null)}>Cancel</Button>
          <Button
            variant="danger"
            loading={revoke.isPending}
            onClick={() => revoke.mutate(confirming.id, { onSuccess: () => setConfirming(null) })}
          >
            Revoke token
          </Button>
        </div>
      )}
      {revoke.isError && (
        <div className="tokens-revoke" role="alert">
          <p>{errorMessage(revoke.error)}</p>
        </div>
      )}
      {(tokens.data.tokens.length > 0 || list.filtered) && (
        <div className="tokens-bar">
          <FilterBar list={list} rows={tokens.data.tokens} shown={shown.length} noun={['token', 'tokens']} searchLabel="Search tokens" />
        </div>
      )}
      <DataTable
        label="Your CLI tokens"
        sorting={list.sorting}
        columns={columns}
        rows={shown}
        rowKey={(token) => token.id}
        minWidth={820}
        empty={
          list.filtered ? (
            <p className="tokens-none">No token matches the filters.</p>
          ) : (
            <EmptyState title="You have no CLI tokens">
              Run &quot;yumdrake login&quot; in a terminal, or create a token below for a script.
            </EmptyState>
          )
        }
      />
    </>
  )
}

export function TokensPage() {
  return (
    <>
      <PageHeader
        title="CLI"
        lead="The CLI talks to the same service with the same permissions. Its runs appear in Runs next to the ones started here."
      />
      <CodeBlock label="CLI usage">{CLI_USAGE}</CodeBlock>
      <Card flush>
        <div className="tokens-head">
          <h2>Your CLI tokens</h2>
          <div className="tokens-sub">A token carries your own role and scope, never more</div>
        </div>
        <TokenList />
      </Card>
      <CreateTokenCard />
    </>
  )
}
