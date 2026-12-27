import { useState } from 'react'
import type { FormEvent } from 'react'
import type { ApiError } from '../../api/error'
import type { CreateGithubConnectionRequest, GithubConnection, GithubMethod, UpdateGithubConnectionRequest } from '../../api/types'
import { Button, Card, DataTable, EmptyState, ErrorState, Field, FilterBar, Loading, Select, TextInput, useListView } from '../../ui'
import type { DataColumn, ListField } from '../../ui'
import { fieldForMessage, useCreateGithubConnection, useGithubConnections, useUpdateGithubConnection } from './connectionsQueries'
import './connections.css'

const accessWords: Record<string, string> = { app: 'GitHub App', token: 'Access token' }

const connectionFields: ListField<GithubConnection>[] = [
  { key: 'owner', label: 'Owner', sort: (connection) => connection.owner },
  { key: 'access', label: 'Access', values: (connection) => connection.method, valueLabel: (value) => accessWords[value] ?? value, sort: (connection) => accessWords[connection.method] },
  { key: 'created', label: 'Connected', kind: 'time', sort: (connection) => connection.created_at },
]

const tokenFields = ['owner', 'token'] as const
const appFields = ['owner', 'app_id', 'installation_id', 'private_key'] as const

function ConnectForm({ onClose }: { onClose: () => void }) {
  const create = useCreateGithubConnection()
  const [owner, setOwner] = useState('')
  const [method, setMethod] = useState<GithubMethod>('app')
  const [token, setToken] = useState('')
  const [appId, setAppId] = useState('')
  const [installationId, setInstallationId] = useState('')
  const [privateKey, setPrivateKey] = useState('')

  const [error, setError] = useState<ApiError | null>(null)
  const failedField = error ? fieldForMessage<string>(error.message, method === 'app' ? appFields : tokenFields) : undefined
  const messageFor = (field: string) => (error && failedField === field ? error.message : undefined)

  async function submit(event: FormEvent) {
    event.preventDefault()
    const request: CreateGithubConnectionRequest =
      method === 'token'
        ? { owner: owner.trim(), method, token }
        : {
            owner: owner.trim(),
            method,
            app_id: Number(appId) || 0,
            installation_id: Number(installationId) || 0,
            private_key: privateKey,
          }
    // Secrets never stay in the form, whatever the result.
    setToken('')
    setPrivateKey('')
    setError(null)
    try {
      await create.mutateAsync(request)
      onClose()
    } catch (failure) {
      setError(failure as ApiError)
    } finally {
      // The request body holds the secrets: do not leave it in the mutation cache.
      create.reset()
    }
  }

  return (
    <Card>
      <form className="conn-form" onSubmit={(event) => void submit(event)} noValidate>
        <h2>Connect GitHub</h2>
        <div className="conn-grid">
          <Field label="Organisation or owner" error={messageFor('owner')}>
            <TextInput placeholder="example-org" autoComplete="off" value={owner} onChange={(event) => setOwner(event.target.value)} />
          </Field>
          <Field label="Access method">
            <Select value={method} onChange={(event) => setMethod(event.target.value as GithubMethod)}>
              <option value="app">GitHub App (recommended)</option>
              <option value="token">Access token</option>
            </Select>
          </Field>
        </div>
        {method === 'token' ? (
          <Field label="Access token" error={messageFor('token')} hint="Stored encrypted and never shown again.">
            <TextInput type="password" autoComplete="off" value={token} onChange={(event) => setToken(event.target.value)} />
          </Field>
        ) : (
          <>
            <div className="conn-grid">
              <Field label="App ID" error={messageFor('app_id')}>
                <TextInput inputMode="numeric" autoComplete="off" value={appId} onChange={(event) => setAppId(event.target.value)} />
              </Field>
              <Field label="Installation ID" error={messageFor('installation_id')}>
                <TextInput inputMode="numeric" autoComplete="off" value={installationId} onChange={(event) => setInstallationId(event.target.value)} />
              </Field>
            </div>
            <Field label="Private key" error={messageFor('private_key')} hint="Paste the PEM file. It is stored encrypted and never shown again.">
              <textarea
                className="conn-textarea"
                autoComplete="off"
                spellCheck={false}
                value={privateKey}
                onChange={(event) => setPrivateKey(event.target.value)}
              />
            </Field>
          </>
        )}
        <p className="conn-hint">Read-only access to the chosen repositories is enough.</p>
        {error && !failedField && (
          <p className="conn-error" role="alert">
            {error.message}
          </p>
        )}
        <div className="conn-actions">
          <Button type="submit" variant="primary" loading={create.isPending}>
            Save connection
          </Button>
          <Button onClick={onClose}>Cancel</Button>
        </div>
      </form>
    </Card>
  )
}

/** Shown in place of a stored secret that an edit keeps; Replace reveals the input. */
function UnchangedSecret({ label, onReplace }: { label: string; onReplace: () => void }) {
  return (
    <div className="ui-field">
      <span className="ui-field-label">{label}</span>
      <div>
        <span>Unchanged</span>{' '}
        <Button size="sm" aria-label={`Replace ${label.toLowerCase()}`} onClick={onReplace}>
          Replace
        </Button>
      </div>
    </div>
  )
}

function EditForm({ connection, onClose }: { connection: GithubConnection; onClose: () => void }) {
  const update = useUpdateGithubConnection()
  const [method, setMethod] = useState<GithubMethod>(connection.method)
  const [token, setToken] = useState('')
  const [appId, setAppId] = useState(connection.app_id > 0 ? String(connection.app_id) : '')
  const [installationId, setInstallationId] = useState(connection.installation_id > 0 ? String(connection.installation_id) : '')
  const [privateKey, setPrivateKey] = useState('')
  const [replacingSecret, setReplacingSecret] = useState(false)
  // A stored secret is kept only while the method stays the one it was stored for.
  const keepsStoredSecret = method === connection.method && !replacingSecret

  const [error, setError] = useState<ApiError | null>(null)
  const failedField = error ? fieldForMessage<string>(error.message, method === 'app' ? appFields : tokenFields) : undefined
  const messageFor = (field: string) => (error && failedField === field ? error.message : undefined)

  async function submit(event: FormEvent) {
    event.preventDefault()
    const request: UpdateGithubConnectionRequest =
      method === 'token'
        ? { version: connection.version, method, ...(token === '' ? {} : { token }) }
        : {
            version: connection.version,
            method,
            app_id: Number(appId) || 0,
            installation_id: Number(installationId) || 0,
            ...(privateKey === '' ? {} : { private_key: privateKey }),
          }
    // Secrets never stay in the form, whatever the result.
    setToken('')
    setPrivateKey('')
    setError(null)
    try {
      await update.mutateAsync({ id: connection.id, request })
      onClose()
    } catch (failure) {
      setError(failure as ApiError)
    } finally {
      // The request body holds the secrets: do not leave it in the mutation cache.
      update.reset()
    }
  }

  return (
    <Card>
      <form className="conn-form" onSubmit={(event) => void submit(event)} noValidate>
        <h2>{`Edit ${connection.owner}`}</h2>
        <div className="conn-grid">
          <Field label="Organisation or owner" hint="It cannot change. For another owner, create a new connection.">
            <TextInput autoComplete="off" readOnly value={connection.owner} />
          </Field>
          <Field label="Access method">
            <Select value={method} onChange={(event) => setMethod(event.target.value as GithubMethod)}>
              <option value="app">GitHub App (recommended)</option>
              <option value="token">Access token</option>
            </Select>
          </Field>
        </div>
        {method === 'token' ? (
          keepsStoredSecret ? (
            <UnchangedSecret label="Access token" onReplace={() => setReplacingSecret(true)} />
          ) : (
            <Field label="Access token" error={messageFor('token')} hint="Stored encrypted and never shown again.">
              <TextInput type="password" autoComplete="off" value={token} onChange={(event) => setToken(event.target.value)} />
            </Field>
          )
        ) : (
          <>
            <div className="conn-grid">
              <Field label="App ID" error={messageFor('app_id')}>
                <TextInput inputMode="numeric" autoComplete="off" value={appId} onChange={(event) => setAppId(event.target.value)} />
              </Field>
              <Field label="Installation ID" error={messageFor('installation_id')}>
                <TextInput
                  inputMode="numeric"
                  autoComplete="off"
                  value={installationId}
                  onChange={(event) => setInstallationId(event.target.value)}
                />
              </Field>
            </div>
            {keepsStoredSecret ? (
              <UnchangedSecret label="Private key" onReplace={() => setReplacingSecret(true)} />
            ) : (
              <Field label="Private key" error={messageFor('private_key')} hint="Paste the PEM file. It is stored encrypted and never shown again.">
                <textarea
                  className="conn-textarea"
                  autoComplete="off"
                  spellCheck={false}
                  value={privateKey}
                  onChange={(event) => setPrivateKey(event.target.value)}
                />
              </Field>
            )}
          </>
        )}
        <p className="conn-hint">Read-only access to the chosen repositories is enough.</p>
        {error && !failedField && (
          <p className="conn-error" role="alert">
            {error.message}
          </p>
        )}
        <div className="conn-actions">
          <Button type="submit" variant="primary" loading={update.isPending}>
            Save changes
          </Button>
          <Button onClick={onClose}>Cancel</Button>
        </div>
      </form>
    </Card>
  )
}

export function GitHubSection() {
  const connections = useGithubConnections()
  const [formOpen, setFormOpen] = useState(false)
  const [editing, setEditing] = useState<GithubConnection | null>(null)
  const list = useListView({ fields: connectionFields, defaultSort: { key: 'owner', direction: 'asc' }, text: (connection: GithubConnection) => connection.owner })
  const all = connections.data?.connections ?? []
  const shown = list.apply(all)

  function openEdit(connection: GithubConnection) {
    setFormOpen(false)
    setEditing(connection)
  }

  const columns: DataColumn<GithubConnection>[] = [
    { key: 'owner', header: 'Organisation or owner', sortKey: 'owner', render: (connection) => <span className="conn-name">{connection.owner}</span> },
    { key: 'method', header: 'Access', sortKey: 'access', render: (connection) => (connection.method === 'app' ? 'GitHub App' : 'Access token') },
    {
      key: 'details',
      header: 'Details',
      render: (connection) =>
        connection.method === 'app' ? `App ${connection.app_id}, installation ${connection.installation_id}` : 'Stored encrypted',
    },
    {
      key: 'edit',
      header: 'Edit',
      render: (connection) => (
        <Button size="sm" aria-label={`Edit ${connection.owner}`} onClick={() => openEdit(connection)}>
          Edit
        </Button>
      ),
    },
  ]

  return (
    <>
      <div className="conn-intro">
        <p>
          Yumdrake reads every YAML file, jobs and inventory, from GitHub, and the copy-config step reads env files from GitHub. Both use
          the connections here.
        </p>
        {!formOpen && (
          <Button
            variant="primary"
            onClick={() => {
              setEditing(null)
              setFormOpen(true)
            }}
          >
            Connect GitHub
          </Button>
        )}
      </div>
      {formOpen && <ConnectForm onClose={() => setFormOpen(false)} />}
      {editing && <EditForm key={editing.id} connection={editing} onClose={() => setEditing(null)} />}
      {connections.isPending && <Loading />}
      {connections.error && <ErrorState error={connections.error} onRetry={() => void connections.refetch()} />}
      {connections.data && (all.length > 0 || list.filtered) && <FilterBar list={list} rows={all} shown={shown.length} noun={['connection', 'connections']} searchLabel="Search GitHub connections" />}
      {connections.data && (
        <Card flush>
          <DataTable
            label="GitHub connections"
            columns={columns}
            rows={shown}
            rowKey={(connection) => connection.id}
            minWidth={560}
            sorting={list.sorting}
            empty={
              list.filtered ? (
                <EmptyState title="No connections match" />
              ) : (
                <EmptyState title="No GitHub connections">
                  Connect an organisation or owner so Yumdrake can read your repositories.
                </EmptyState>
              )
            }
          />
        </Card>
      )}
    </>
  )
}
