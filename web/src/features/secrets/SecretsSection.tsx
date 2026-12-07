import { useState } from 'react'
import type { FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import type { SecretRef } from '../../api/types'
import { Button, Card, ConfirmDialog, DataTable, EmptyState, ErrorState, Field, Loading, Note, TextInput, Time, type DataColumn } from '../../ui'
import { useCreateSecret, useDeleteSecret, useSecrets, useUpdateSecret } from './secretsQueries'
import '../admin/connections.css'
import './secrets.css'

// The same rules as the server (internal/store/secretrules.go), so a mistake is caught before a request is made.
const NAME_PATTERN = /^[a-z][a-z0-9_]{0,62}$/
const ARN_PATTERN = /^arn:aws:secretsmanager:[a-z]{2}(?:-[a-z]+)+-\d+:(\d{12}):secret:([A-Za-z0-9/_+=.@-]+)$/
const MAX_LABEL = 200
const MAX_ARN = 2048
// eslint-disable-next-line no-control-regex -- the point is to find control characters
const CONTROL_CHARACTER = /[\u0000-\u001f\u007f-\u009f]/

export function nameProblem(name: string): string {
  return NAME_PATTERN.test(name)
    ? ''
    : 'Name must start with a lowercase letter and use only lowercase letters, digits and _ (up to 63 characters)'
}

export function labelProblem(label: string): string {
  if (label.trim() === '') return 'Label is required'
  if ([...label.trim()].length > MAX_LABEL) return `Label is at most ${MAX_LABEL} characters`
  if (CONTROL_CHARACTER.test(label)) return 'Label cannot contain control characters'
  return ''
}

// ANY_SECRET_NAME as the prefix means any secret name in the account is allowed.
const ANY_SECRET_NAME = '*'

export function arnProblem(arn: string, account: string, prefix: string): string {
  const match = ARN_PATTERN.exec(arn.trim())
  if (arn.trim().length > MAX_ARN || !match) {
    return `ARN must be a Secrets Manager ARN, like arn:aws:secretsmanager:eu-west-1:${account}:secret:${prefix === ANY_SECRET_NAME ? '' : prefix}name-AbC123`
  }
  // The account is not checked here: besides Yumdrake's own it may be any account of the
  // inventory that is not read-only, which only the server knows.
  if (prefix === ANY_SECRET_NAME) return ''
  const secretName = match[2] ?? ''
  if (!secretName.startsWith(prefix) || secretName.length === prefix.length) {
    return `The secret name in the ARN must start with ${prefix}`
  }
  return ''
}

interface Problems {
  name?: string
  label?: string
  arn?: string
}

interface FormProps {
  /** The secret being edited; absent for the add form. */
  secret?: SecretRef
  account: string
  prefix: string
  onDone?: () => void
}

function SecretForm({ secret, account, prefix, onDone }: FormProps) {
  const create = useCreateSecret()
  const update = useUpdateSecret()
  const editing = secret !== undefined
  const [name, setName] = useState(secret?.name ?? '')
  const [label, setLabel] = useState(secret?.label ?? '')
  const [arn, setArn] = useState(secret?.arn ?? '')
  const [problems, setProblems] = useState<Problems>({})
  const [failure, setFailure] = useState('')
  const pending = create.isPending || update.isPending
  // Without the account no ARN can be right, so nothing can be added.
  const blocked = account === ''

  async function submit(event: FormEvent) {
    event.preventDefault()
    setFailure('')
    const found: Problems = {}
    if (!editing && nameProblem(name) !== '') found.name = nameProblem(name)
    if (labelProblem(label) !== '') found.label = labelProblem(label)
    if (arnProblem(arn, account, prefix) !== '') found.arn = arnProblem(arn, account, prefix)
    setProblems(found)
    if (Object.keys(found).length > 0) return
    try {
      if (secret) {
        await update.mutateAsync({ id: secret.id, request: { label: label.trim(), arn: arn.trim() } })
      } else {
        await create.mutateAsync({ name, label: label.trim(), arn: arn.trim() })
        setName('')
        setLabel('')
        setArn('')
      }
      onDone?.()
    } catch (error) {
      setFailure(errorMessage(error))
    }
  }

  const title = secret ? `Edit ${secret.name}` : 'Add a secret'
  return (
    <form className="conn-form" aria-label={title} onSubmit={(event) => void submit(event)} noValidate>
      <h2>{title}</h2>
      <div className="conn-grid">
        <Field label="Name" error={problems.name} hint={editing ? 'Job files refer to this name, so it cannot change.' : 'How job files refer to it.'}>
          <TextInput
            value={name}
            readOnly={editing}
            autoComplete="off"
            spellCheck={false}
            className="mono"
            onChange={(event) => setName(event.target.value)}
          />
        </Field>
        <Field label="Label" error={problems.label} hint="What people see.">
          <TextInput value={label} autoComplete="off" onChange={(event) => setLabel(event.target.value)} />
        </Field>
      </div>
      <Field label="ARN" error={problems.arn} hint="The ARN of the secret in AWS Secrets Manager, not its value.">
        <TextInput value={arn} autoComplete="off" spellCheck={false} className="mono" onChange={(event) => setArn(event.target.value)} />
      </Field>
      {failure && <Note tone="error">{failure}</Note>}
      <div className="conn-actions">
        <Button type="submit" variant="primary" loading={pending} disabled={blocked}>
          {editing ? 'Save changes' : 'Add secret'}
        </Button>
        {editing && (
          <Button onClick={onDone} disabled={pending}>
            Cancel
          </Button>
        )}
      </div>
    </form>
  )
}

/** `readOnly` (view_secrets without manage_secrets) lists the references and offers no way to change them. */
export function SecretsSection({ readOnly = false }: { readOnly?: boolean }) {
  const secrets = useSecrets()
  const remove = useDeleteSecret()
  const [editing, setEditing] = useState<SecretRef | null>(null)
  const [deleting, setDeleting] = useState<SecretRef | null>(null)

  if (secrets.isPending) return <Loading />
  if (secrets.isError) return <ErrorState error={secrets.error} onRetry={() => void secrets.refetch()} />

  const { account, prefix } = secrets.data
  const columns: DataColumn<SecretRef>[] = [
    { key: 'label', header: 'Label', render: (secret) => secret.label },
    { key: 'name', header: 'Name', render: (secret) => <span className="mono">{secret.name}</span> },
    { key: 'arn', header: 'ARN', render: (secret) => <span className="mono secrets-arn">{secret.arn}</span> },
    {
      key: 'updated',
      header: 'Updated',
      render: (secret) => (
        <span className="secrets-updated">
          <Time iso={secret.updated_at} />
          {secret.updated_by_name && <span className="secrets-by">by {secret.updated_by_name}</span>}
        </span>
      ),
    },
  ]
  if (!readOnly) {
    columns.push({
      key: 'actions',
      header: <span className="ui-visually-hidden">Actions</span>,
      render: (secret) => (
        <span className="secrets-actions">
          <Button size="sm" aria-label={`Edit ${secret.name}`} onClick={() => setEditing(secret)}>
            Edit
          </Button>
          <Button size="sm" variant="danger" aria-label={`Delete ${secret.name}`} onClick={() => setDeleting(secret)}>
            Delete
          </Button>
        </span>
      ),
    })
  }

  const confirmDelete = () => {
    if (deleting === null) return
    const id = deleting.id
    setDeleting(null)
    remove.reset()
    remove.mutate(id)
  }

  return (
    <div>
      <div className="conn-intro">
        {readOnly ? (
          <p>Yumdrake stores only the reference. The value stays in AWS Secrets Manager.</p>
        ) : account === '' ? (
          <p>Secrets cannot be added yet: set YUMDRAKE_SECRETS_ACCOUNT on the orchestrator to the AWS account Yumdrake runs in.</p>
        ) : (
          <p>
            Yumdrake stores only the reference. Put the value in AWS Secrets Manager under {prefix === ANY_SECRET_NAME ? 'any secret name' : prefix} in account {account} or in the account of an environment. A step can only use a secret of the account its task runs in.
          </p>
        )}
      </div>
      {remove.error && <Note tone="error">{errorMessage(remove.error)}</Note>}
      {!readOnly && (
        <Card>
          {editing ? (
            <SecretForm key={editing.id} secret={editing} account={account} prefix={prefix} onDone={() => setEditing(null)} />
          ) : (
            <SecretForm account={account} prefix={prefix} />
          )}
        </Card>
      )}
      <Card>
        <DataTable
          label="Secrets"
          columns={columns}
          rows={secrets.data.secrets}
          rowKey={(secret) => secret.id}
          empty={<EmptyState title="No secrets yet." />}
        />
      </Card>
      <ConfirmDialog
        open={deleting !== null}
        title={`Delete ${deleting?.name ?? ''}?`}
        body="Only the reference is removed; the value stays in AWS Secrets Manager. Job files that use this name stop working."
        confirmLabel="Delete secret"
        danger
        onConfirm={confirmDelete}
        onCancel={() => setDeleting(null)}
      />
    </div>
  )
}
