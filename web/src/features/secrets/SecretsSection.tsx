import { useState } from 'react'
import type { FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import type { SecretRef } from '../../api/types'
import { Button, Card, ConfirmDialog, DataTable, EmptyState, ErrorState, Field, FilterBar, Loading, Note, TextInput, Time, useListView, type DataColumn, type ListField } from '../../ui'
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

const OWNER_PATTERN = /^(#[a-z0-9][a-z0-9._-]{0,79}|[UW][A-Z0-9]{8,20})$/
const DATE_PATTERN = /^\d{4}-\d{2}-\d{2}$/

/** An owner is a Slack channel or member ID; "" means none. */
export function ownerProblem(owner: string): string {
  const value = owner.trim()
  return value === '' || OWNER_PATTERN.test(value) ? '' : 'Owner must be a Slack channel like #team-payments or a Slack member ID'
}

export function rotateByProblem(rotateBy: string): string {
  return rotateBy === '' || DATE_PATTERN.test(rotateBy) ? '' : 'Rotate by must be a date'
}

const DAY_MS = 86_400_000

/** Whole days since the value last changed, by the clock; 0 is today. */
export function ageInDays(iso: string, now: number = Date.now()): number {
  return Math.max(0, Math.floor((now - Date.parse(iso)) / DAY_MS))
}

export function ageText(days: number): string {
  if (days === 0) return 'today'
  return days === 1 ? '1 day ago' : `${days} days ago`
}

const rotationLabels: Record<string, string> = { overdue: 'Overdue', scheduled: 'Has a rotate-by date', none: 'No rotate-by date' }
const rotationOf = (secret: SecretRef) => (secret.overdue ? 'overdue' : secret.rotate_by === null ? 'none' : 'scheduled')

const fields: ListField<SecretRef>[] = [
  { key: 'label', label: 'Label', sort: (secret) => secret.label },
  { key: 'name', label: 'Name', sort: (secret) => secret.name },
  { key: 'arn', label: 'ARN', sort: (secret) => secret.arn },
  { key: 'owner', label: 'Owner', values: (secret) => secret.owner, empty: 'No owner', sort: (secret) => secret.owner },
  { key: 'rotation', label: 'Rotation', values: rotationOf, valueLabel: (value) => rotationLabels[value] ?? value },
  { key: 'changed', label: 'Value changed', kind: 'time', time: (secret) => secret.value_changed_at, sort: (secret) => secret.value_changed_at },
  { key: 'rotate', label: 'Rotate by', kind: 'due', sort: (secret) => secret.rotate_by },
  { key: 'updated', label: 'Updated', kind: 'time', time: (secret) => secret.updated_at, sort: (secret) => secret.updated_at },
  { key: 'updated_by', label: 'Updated by', values: (secret) => secret.updated_by_name, empty: 'Unknown', sort: (secret) => secret.updated_by_name },
]

interface Problems {
  name?: string
  label?: string
  arn?: string
  rotateBy?: string
  owner?: string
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
  const [rotateBy, setRotateBy] = useState(secret?.rotate_by ?? '')
  const [owner, setOwner] = useState(secret?.owner ?? '')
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
    if (rotateByProblem(rotateBy) !== '') found.rotateBy = rotateByProblem(rotateBy)
    if (ownerProblem(owner) !== '') found.owner = ownerProblem(owner)
    setProblems(found)
    if (Object.keys(found).length > 0) return
    try {
      if (secret) {
        await update.mutateAsync({
          id: secret.id,
          request: { label: label.trim(), arn: arn.trim(), rotate_by: rotateBy, owner: owner.trim() },
        })
      } else {
        await create.mutateAsync({
          name,
          label: label.trim(),
          arn: arn.trim(),
          ...(rotateBy !== '' ? { rotate_by: rotateBy } : {}),
          ...(owner.trim() !== '' ? { owner: owner.trim() } : {}),
        })
        setName('')
        setLabel('')
        setArn('')
        setRotateBy('')
        setOwner('')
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
      <div className="conn-grid">
        <Field
          label="Rotate by"
          error={problems.rotateBy}
          hint="Owner is reminded 14 and 3 days before. Plans that use it after this date show a warning."
        >
          <TextInput type="date" value={rotateBy} onChange={(event) => setRotateBy(event.target.value)} />
        </Field>
        <Field label="Owner" error={problems.owner} hint="Slack channel like #team-payments or a member ID like U0123ABCD.">
          <TextInput
            value={owner}
            autoComplete="off"
            spellCheck={false}
            className="mono"
            onChange={(event) => setOwner(event.target.value)}
          />
        </Field>
      </div>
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
  const list = useListView({ fields, defaultSort: { key: 'name', direction: 'asc' }, text: (secret) => `${secret.name} ${secret.label} ${secret.arn}` })
  const remove = useDeleteSecret()
  const markRotated = useUpdateSecret()
  const [editing, setEditing] = useState<SecretRef | null>(null)
  const [deleting, setDeleting] = useState<SecretRef | null>(null)
  const [rotating, setRotating] = useState<SecretRef | null>(null)

  if (secrets.isPending) return <Loading />
  if (secrets.isError) return <ErrorState error={secrets.error} onRetry={() => void secrets.refetch()} />

  const { account, prefix } = secrets.data
  const shown = list.apply(secrets.data.secrets)
  const columns: DataColumn<SecretRef>[] = [
    { key: 'label', sortKey: 'label', header: 'Label', render: (secret) => secret.label },
    { key: 'name', sortKey: 'name', header: 'Name', render: (secret) => <span className="mono">{secret.name}</span> },
    { key: 'arn', sortKey: 'arn', header: 'ARN', render: (secret) => <span className="mono secrets-arn">{secret.arn}</span> },
    {
      key: 'changed',
      sortKey: 'changed',
      header: 'Value changed',
      render: (secret) =>
        secret.value_changed_at === null ? (
          <span className="secrets-unknown" title="Changed before Yumdrake recorded this">
            unknown
          </span>
        ) : (
          <span className="secrets-updated">
            <time dateTime={secret.value_changed_at}>{secret.value_changed_at.slice(0, 10)}</time>
            <span className="secrets-age">{ageText(ageInDays(secret.value_changed_at))}</span>
          </span>
        ),
    },
    {
      key: 'rotate',
      sortKey: 'rotate',
      header: 'Rotate by',
      render: (secret) => (
        <span className="secrets-updated">
          <span>{secret.rotate_by ?? '—'}</span>
          {secret.overdue && <span className="secrets-overdue">Overdue</span>}
          {secret.owner !== '' && <span className="secrets-owner">{`Owner ${secret.owner}`}</span>}
        </span>
      ),
    },
    {
      key: 'updated',
      sortKey: 'updated',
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
          <Button size="sm" aria-label={`Mark ${secret.name} rotated`} onClick={() => setRotating(secret)}>
            Mark rotated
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

  const confirmRotated = () => {
    if (rotating === null) return
    const id = rotating.id
    setRotating(null)
    markRotated.reset()
    markRotated.mutate({ id, request: { rotated: true } })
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
      {markRotated.error && <Note tone="error">{errorMessage(markRotated.error)}</Note>}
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
        {(secrets.data.secrets.length > 0 || list.filtered) && (
          <div className="secrets-bar">
            <FilterBar list={list} rows={secrets.data.secrets} shown={shown.length} noun={['secret', 'secrets']} searchLabel="Search secrets" />
          </div>
        )}
        <DataTable
          label="Secrets"
          sorting={list.sorting}
          columns={columns}
          rows={shown}
          rowKey={(secret) => secret.id}
          empty={list.filtered ? <p className="secrets-none">No secret matches the filters.</p> : <EmptyState title="No secrets yet." />}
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
      <ConfirmDialog
        open={rotating !== null}
        title={`Mark ${rotating?.name ?? ''} rotated?`}
        body="Records now as when the value last changed. Do this after you change the value in AWS Secrets Manager. A rotate-by date that has passed is cleared; set the next one with Edit."
        confirmLabel="Mark rotated"
        onConfirm={confirmRotated}
        onCancel={() => setRotating(null)}
      />
    </div>
  )
}
