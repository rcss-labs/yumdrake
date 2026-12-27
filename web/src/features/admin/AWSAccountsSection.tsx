import { useState } from 'react'
import type { FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import type { ApiError } from '../../api/error'
import type { AwsAccount, AwsCredentialInput, AwsCredentialView, AwsMethod } from '../../api/types'
import { Button, Card, DataTable, EmptyState, ErrorState, Field, FilterBar, Loading, Select, TextInput, useListView } from '../../ui'
import type { DataColumn, ListField } from '../../ui'
import {
  fieldForMessage,
  useAwsAccounts,
  useCreateAwsAccount,
  useTestAwsAccount,
  useUpdateAwsAccount,
} from './connectionsQueries'
import './connections.css'

/** AWS error codes the test can return, in plain words. */
const testFailureWords: Record<string, string> = {
  AccountMismatch: 'The credentials belong to a different AWS account',
  AccessDenied: 'AWS denied access: check the role or key permissions',
  InvalidClientTokenId: 'AWS does not recognise this access key',
  SignatureDoesNotMatch: 'The secret access key does not match the access key ID',
  ExpiredToken: 'The credentials have expired',
}

const methodWords: Record<string, string> = { role: 'Role', key: 'Access key' }

const accountFields: ListField<AwsAccount>[] = [
  { key: 'name', label: 'Name', sort: (account) => account.name },
  { key: 'id', label: 'Account ID', sort: (account) => account.account_id },
  { key: 'discovery', label: 'Discovery', values: (account) => account.discovery.method, valueLabel: (value) => methodWords[value] ?? value, sort: (account) => methodWords[account.discovery.method] },
  { key: 'deploy', label: 'Deployment', values: (account) => account.deploy.method, valueLabel: (value) => methodWords[value] ?? value, sort: (account) => methodWords[account.deploy.method] },
  { key: 'environment', label: 'Environment', values: (account) => account.environments, empty: 'None yet' },
  { key: 'environmentcount', label: 'Number of environments', kind: 'number', sort: (account) => account.environments.length },
]
const accountText = (account: AwsAccount) => `${account.name} ${account.account_id}`

function describeCredential(view: AwsCredentialView) {
  if (view.method === 'role') {
    return <span className="mono">{view.role_arn}</span>
  }
  return `Access key ending ${view.access_key_id_last4}`
}

function TestCell({ account }: { account: AwsAccount }) {
  const test = useTestAwsAccount()
  const result = test.data
  return (
    <div className="conn-test">
      <Button size="sm" loading={test.isPending} aria-label={`Test ${account.name}`} onClick={() => test.mutate(account.id)}>
        Test
      </Button>
      {result?.ok && (
        <p className="conn-result" data-ok="true">
          {result.message || 'The connection works'}
        </p>
      )}
      {result && !result.ok && (
        <p className="conn-result" data-ok="false" role="alert">
          {testFailureWords[result.error_code] ?? `AWS refused the test with ${result.error_code || 'an error'}`}
        </p>
      )}
      {test.error && (
        <p className="conn-result" data-ok="false" role="alert">
          {errorMessage(test.error)}
        </p>
      )}
    </div>
  )
}

interface CredentialDraft {
  method: AwsMethod
  roleArn: string
  externalId: string
  accessKeyId: string
  secretAccessKey: string
  /** Edit only: the stored secret stays unless the user pressed Replace. */
  replacingSecret: boolean
}

const emptyCredential: CredentialDraft = {
  method: 'role',
  roleArn: '',
  externalId: '',
  accessKeyId: '',
  secretAccessKey: '',
  replacingSecret: false,
}

function toInput(draft: CredentialDraft): AwsCredentialInput {
  if (draft.method === 'role') {
    return {
      method: 'role',
      role_arn: draft.roleArn.trim(),
      ...(draft.externalId.trim() === '' ? {} : { external_id: draft.externalId.trim() }),
    }
  }
  return { method: 'key', access_key_id: draft.accessKeyId.trim(), secret_access_key: draft.secretAccessKey }
}

/** For an edit: an empty key ID or secret is left out, so the stored one is kept. */
function toEditInput(draft: CredentialDraft): AwsCredentialInput {
  if (draft.method === 'role') {
    return toInput(draft)
  }
  const accessKeyId = draft.accessKeyId.trim()
  return {
    method: 'key',
    ...(accessKeyId === '' ? {} : { access_key_id: accessKeyId }),
    ...(draft.secretAccessKey === '' ? {} : { secret_access_key: draft.secretAccessKey }),
  }
}

function draftFromView(view: AwsCredentialView): CredentialDraft {
  return { ...emptyCredential, method: view.method, roleArn: view.role_arn, externalId: view.external_id }
}

interface CredentialBlockProps {
  title: string
  draft: CredentialDraft
  /** The stored credential when editing an account. */
  stored?: AwsCredentialView
  error?: string
  onChange: (next: CredentialDraft) => void
}

function CredentialBlock({ title, draft, stored, error, onChange }: CredentialBlockProps) {
  const set = (patch: Partial<CredentialDraft>) => onChange({ ...draft, ...patch })
  const storedKey = stored?.method === 'key' && draft.method === 'key' ? stored : undefined
  return (
    <fieldset className="conn-block">
      <legend>{title}</legend>
      <Field label={`${title} access method`}>
        <Select value={draft.method} onChange={(event) => set({ method: event.target.value as AwsMethod })}>
          <option value="role">Role (recommended)</option>
          <option value="key">Access key and secret key</option>
        </Select>
      </Field>
      {draft.method === 'role' ? (
        <>
          <Field label={`${title} role ARN`} hint="Yumdrake assumes this role when it needs it; nothing long-lived is stored.">
            <TextInput
              className="mono"
              autoComplete="off"
              placeholder="arn:aws:iam::444444444444:role/yumdrake"
              value={draft.roleArn}
              onChange={(event) => set({ roleArn: event.target.value })}
            />
          </Field>
          <Field label={`${title} external ID`} hint="Optional.">
            <TextInput autoComplete="off" value={draft.externalId} onChange={(event) => set({ externalId: event.target.value })} />
          </Field>
        </>
      ) : (
        <>
          <Field label={`${title} access key ID`}>
            <TextInput
              className="mono"
              autoComplete="off"
              placeholder={storedKey ? `Unchanged (ending ${storedKey.access_key_id_last4})` : undefined}
              value={draft.accessKeyId}
              onChange={(event) =>
                set({ accessKeyId: event.target.value, replacingSecret: draft.replacingSecret || event.target.value.trim() !== '' })
              }
            />
          </Field>
          {storedKey && !draft.replacingSecret ? (
            <div className="ui-field">
              <span className="ui-field-label">{`${title} secret access key`}</span>
              <div>
                <span>Unchanged</span>{' '}
                <Button size="sm" aria-label={`Replace ${title} secret access key`} onClick={() => set({ replacingSecret: true })}>
                  Replace
                </Button>
              </div>
            </div>
          ) : (
            <Field label={`${title} secret access key`} hint="Stored encrypted. It can be replaced later but never read back.">
              <TextInput
                type="password"
                autoComplete="off"
                value={draft.secretAccessKey}
                onChange={(event) => set({ secretAccessKey: event.target.value })}
              />
            </Field>
          )}
        </>
      )}
      {error && (
        <p className="conn-error" role="alert">
          {error}
        </p>
      )}
    </fieldset>
  )
}

const fieldNames = ['name', 'account_id', 'discovery', 'deploy'] as const

function ConnectForm({ onClose }: { onClose: () => void }) {
  const create = useCreateAwsAccount()
  const [name, setName] = useState('')
  const [accountId, setAccountId] = useState('')
  const [discovery, setDiscovery] = useState(emptyCredential)
  const [deploy, setDeploy] = useState(emptyCredential)

  const [error, setError] = useState<ApiError | null>(null)
  const failedField = error ? fieldForMessage(error.message, fieldNames) : undefined
  const messageFor = (field: (typeof fieldNames)[number]) => (error && failedField === field ? error.message : undefined)

  async function submit(event: FormEvent) {
    event.preventDefault()
    const request = { name: name.trim(), account_id: accountId.trim(), discovery: toInput(discovery), deploy: toInput(deploy) }
    // Secrets never stay in the form, whatever the result.
    setDiscovery((current) => ({ ...current, secretAccessKey: '' }))
    setDeploy((current) => ({ ...current, secretAccessKey: '' }))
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
        <h2>Connect AWS account</h2>
        <div className="conn-grid">
          <Field label="Name" error={messageFor('name')}>
            <TextInput placeholder="staging" value={name} onChange={(event) => setName(event.target.value)} />
          </Field>
          <Field label="AWS account ID" error={messageFor('account_id')}>
            <TextInput className="mono" placeholder="444444444444" value={accountId} onChange={(event) => setAccountId(event.target.value)} />
          </Field>
        </div>
        <div className="conn-grid">
          <CredentialBlock title="Discovery" draft={discovery} error={messageFor('discovery')} onChange={setDiscovery} />
          <CredentialBlock title="Deployment" draft={deploy} error={messageFor('deploy')} onChange={setDeploy} />
        </div>
        {error && !failedField && (
          <p className="conn-error" role="alert">
            {error.message}
          </p>
        )}
        <div className="conn-actions">
          <Button type="submit" variant="primary" loading={create.isPending}>
            Save account
          </Button>
          <Button onClick={onClose}>Cancel</Button>
        </div>
      </form>
    </Card>
  )
}

function EditForm({ account, onClose }: { account: AwsAccount; onClose: () => void }) {
  const update = useUpdateAwsAccount()
  const [name, setName] = useState(account.name)
  const [discovery, setDiscovery] = useState(() => draftFromView(account.discovery))
  const [deploy, setDeploy] = useState(() => draftFromView(account.deploy))

  const [error, setError] = useState<ApiError | null>(null)
  const failedField = error ? fieldForMessage(error.message, fieldNames) : undefined
  const messageFor = (field: (typeof fieldNames)[number]) => (error && failedField === field ? error.message : undefined)

  async function submit(event: FormEvent) {
    event.preventDefault()
    const request = { version: account.version, name: name.trim(), discovery: toEditInput(discovery), deploy: toEditInput(deploy) }
    // Secrets never stay in the form, whatever the result.
    setDiscovery((current) => ({ ...current, secretAccessKey: '' }))
    setDeploy((current) => ({ ...current, secretAccessKey: '' }))
    setError(null)
    try {
      await update.mutateAsync({ id: account.id, request })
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
        <h2>{`Edit ${account.name}`}</h2>
        <div className="conn-grid">
          <Field label="Name" error={messageFor('name')}>
            <TextInput value={name} onChange={(event) => setName(event.target.value)} />
          </Field>
          <Field label="AWS account ID" hint="It cannot change. To use another account, connect it as a new one.">
            <TextInput className="mono" readOnly value={account.account_id} />
          </Field>
        </div>
        <div className="conn-grid">
          <CredentialBlock
            title="Discovery"
            draft={discovery}
            stored={account.discovery}
            error={messageFor('discovery')}
            onChange={setDiscovery}
          />
          <CredentialBlock title="Deployment" draft={deploy} stored={account.deploy} error={messageFor('deploy')} onChange={setDeploy} />
        </div>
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

export function AWSAccountsSection() {
  const accounts = useAwsAccounts()
  const [formOpen, setFormOpen] = useState(false)
  const [editing, setEditing] = useState<AwsAccount | null>(null)
  const list = useListView({ fields: accountFields, defaultSort: { key: 'name', direction: 'asc' }, text: accountText })
  const all = accounts.data?.accounts ?? []
  const shown = list.apply(all)

  function openEdit(account: AwsAccount) {
    setFormOpen(false)
    setEditing(account)
  }

  const columns: DataColumn<AwsAccount>[] = [
    { key: 'name', header: 'Name', sortKey: 'name', render: (account) => <span className="conn-name">{account.name}</span> },
    // Second, so the Test action is visible without scrolling the wide table sideways.
    { key: 'test', header: 'Connection', render: (account) => <TestCell account={account} /> },
    { key: 'id', header: 'Account ID', sortKey: 'id', render: (account) => <span className="mono">{account.account_id}</span> },
    { key: 'discovery', header: 'Discovery connects with', sortKey: 'discovery', render: (account) => describeCredential(account.discovery) },
    { key: 'deploy', header: 'Deployment connects with', sortKey: 'deploy', render: (account) => describeCredential(account.deploy) },
    {
      key: 'environments',
      header: 'Used by environments',
      sortKey: 'environmentcount',
      render: (account) => (account.environments.length === 0 ? 'None yet' : account.environments.join(', ')),
    },
    {
      key: 'edit',
      header: 'Edit',
      render: (account) => (
        <Button size="sm" aria-label={`Edit ${account.name}`} onClick={() => openEdit(account)}>
          Edit
        </Button>
      ),
    },
  ]

  return (
    <>
      <div className="conn-intro">
        <p>
          Yumdrake can only act in AWS accounts connected here. A role is preferred; an access key also works, encrypted before it is saved
          and never shown again.
        </p>
        {!formOpen && (
          <Button
            variant="primary"
            onClick={() => {
              setEditing(null)
              setFormOpen(true)
            }}
          >
            Connect AWS account
          </Button>
        )}
      </div>
      {formOpen && <ConnectForm onClose={() => setFormOpen(false)} />}
      {editing && <EditForm key={editing.id} account={editing} onClose={() => setEditing(null)} />}
      {accounts.isPending && <Loading />}
      {accounts.error && <ErrorState error={accounts.error} onRetry={() => void accounts.refetch()} />}
      {accounts.data && (all.length > 0 || list.filtered) && <FilterBar list={list} rows={all} shown={shown.length} noun={['account', 'accounts']} searchLabel="Search AWS accounts" />}
      {accounts.data && (
        <Card flush>
          <DataTable
            label="AWS accounts"
            columns={columns}
            rows={shown}
            rowKey={(account) => account.id}
            minWidth={880}
            sorting={list.sorting}
            empty={
              list.filtered ? (
                <EmptyState title="No accounts match" />
              ) : (
                <EmptyState title="No AWS accounts are connected">
                  Connect an account so Yumdrake can discover and deploy services in it.
                </EmptyState>
              )
            }
          />
        </Card>
      )}
    </>
  )
}
