import { useState } from 'react'
import type { FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import type { ApiError } from '../../api/error'
import { Button, Card, ConfirmDialog, DataTable, EmptyState, ErrorState, Field, FilterBar, Loading, Note, TextInput, useListView } from '../../ui'
import type { DataColumn, ListField } from '../../ui'
import {
  useCreateTerraDuckTelConnection,
  useDeleteTerraDuckTelConnection,
  useTerraDuckTelConnections,
  useTestTerraDuckTelConnection,
  useUpdateTerraDuckTelConnection,
} from './terraDuckTelQueries'
import type { TerraDuckTelConnection } from './terraDuckTelQueries'
import './connections.css'

const defaultMinutes = { plan: 30, approval: 1440, apply: 60 }

/** Blank minutes become 0, which the server reads as its default; anything else must be a number above 0 (null: refused). */
function minutesToSeconds(minutes: string): number | null {
  const trimmed = minutes.trim()
  if (trimmed === '') {
    return 0
  }
  if (!/^\d+(\.\d+)?$/.test(trimmed)) {
    return null
  }
  const seconds = Math.round(Number(trimmed) * 60)
  return seconds >= 1 ? seconds : null
}

function splitLabels(text: string): string[] {
  return text
    .split(',')
    .map((label) => label.trim())
    .filter((label) => label !== '')
}

/** 1800 is "30 min", 86400 is "24 h". */
function formatDuration(seconds: number): string {
  if (seconds % 3600 === 0) {
    return `${seconds / 3600} h`
  }
  return `${Math.round(seconds / 60)} min`
}

function ConnectionForm({ connection, onClose }: { connection?: TerraDuckTelConnection; onClose: () => void }) {
  const create = useCreateTerraDuckTelConnection()
  const update = useUpdateTerraDuckTelConnection()
  const [name, setName] = useState('')
  const [url, setUrl] = useState(connection?.url ?? '')
  const [key, setKey] = useState('')
  const [labels, setLabels] = useState(connection?.allowed_labels.join(', ') ?? '')
  const [plan, setPlan] = useState(connection ? String(connection.plan_timeout_seconds / 60) : '')
  const [approval, setApproval] = useState(connection ? String(connection.approval_timeout_seconds / 60) : '')
  const [apply, setApply] = useState(connection ? String(connection.apply_timeout_seconds / 60) : '')
  const [error, setError] = useState<ApiError | null>(null)
  const [refused, setRefused] = useState<{ plan?: string; approval?: string; apply?: string }>({})

  async function submit(event: FormEvent) {
    event.preventDefault()
    const sentKey = key
    const seconds = { plan: minutesToSeconds(plan), approval: minutesToSeconds(approval), apply: minutesToSeconds(apply) }
    const refusal = (name: string, value: number | null) => (value === null ? `${name} must be a number of minutes above 0.` : undefined)
    const problems = {
      plan: refusal('Plan timeout', seconds.plan),
      approval: refusal('Approval timeout', seconds.approval),
      apply: refusal('Apply timeout', seconds.apply),
    }
    setRefused(problems)
    if (problems.plan || problems.approval || problems.apply) {
      return
    }
    const timeouts = {
      plan_timeout_seconds: seconds.plan ?? 0,
      approval_timeout_seconds: seconds.approval ?? 0,
      apply_timeout_seconds: seconds.apply ?? 0,
    }
    // The key never stays in the form, whatever the result.
    setKey('')
    setError(null)
    try {
      if (connection) {
        await update.mutateAsync({
          id: connection.id,
          request: { version: connection.version, url: url.trim(), key: sentKey, allowed_labels: splitLabels(labels), ...timeouts },
        })
      } else {
        await create.mutateAsync({
          name: name.trim(),
          url: url.trim(),
          key: sentKey,
          allowed_labels: splitLabels(labels),
          ...timeouts,
        })
      }
      onClose()
    } catch (failure) {
      setError(failure as ApiError)
    } finally {
      // The request body holds the key: do not leave it in the mutation cache.
      create.reset()
      update.reset()
    }
  }

  const pending = create.isPending || update.isPending

  return (
    <Card>
      <form className="conn-form" onSubmit={(event) => void submit(event)} noValidate>
        <h2>{connection ? `Edit ${connection.name}` : 'Add TerraDuckTel connection'}</h2>
        <div className="conn-grid">
          <Field
            label="Name"
            hint={connection ? 'It cannot change. For another server, add a new connection.' : 'Lower-case letters, digits and hyphens, at most 63.'}
          >
            <TextInput
              autoComplete="off"
              readOnly={connection !== undefined}
              value={connection ? connection.name : name}
              onChange={(event) => setName(event.target.value)}
            />
          </Field>
          <Field label="URL">
            <TextInput
              autoComplete="off"
              placeholder="https://terraducktel.example.com"
              value={url}
              onChange={(event) => setUrl(event.target.value)}
            />
          </Field>
        </div>
        <Field
          label="API key"
          hint={connection ? `Stored encrypted. Shown as tdt_…${connection.key_hint}.` : 'Stored encrypted and never shown again.'}
        >
          <TextInput
            type="password"
            autoComplete="off"
            placeholder={connection ? 'Leave empty to keep the stored key' : undefined}
            value={key}
            onChange={(event) => setKey(event.target.value)}
          />
        </Field>
        <p className="conn-hint">Use an apply-tier key with a workspace allowlist and an expiry.</p>
        <Field label="Allowed labels" hint="Separate labels with commas, for example prod, staging. A connection with no labels cannot be used by any job.">
          <TextInput autoComplete="off" value={labels} onChange={(event) => setLabels(event.target.value)} />
        </Field>
        <div className="conn-grid">
          <Field label="Plan timeout (minutes)" error={refused.plan}>
            <TextInput inputMode="numeric" autoComplete="off" value={plan} onChange={(event) => setPlan(event.target.value)} />
          </Field>
          <Field label="Approval timeout (minutes)" error={refused.approval}>
            <TextInput inputMode="numeric" autoComplete="off" value={approval} onChange={(event) => setApproval(event.target.value)} />
          </Field>
          <Field label="Apply timeout (minutes)" error={refused.apply}>
            <TextInput inputMode="numeric" autoComplete="off" value={apply} onChange={(event) => setApply(event.target.value)} />
          </Field>
        </div>
        <p className="conn-hint">
          Blank timeouts use the defaults: {defaultMinutes.plan} minutes to plan, {defaultMinutes.approval} minutes to wait for approval,{' '}
          {defaultMinutes.apply} minutes to apply.
        </p>
        {error && (
          <p className="conn-error" role="alert">
            {error.message}
          </p>
        )}
        <div className="conn-actions">
          <Button type="submit" variant="primary" loading={pending}>
            {connection ? 'Save changes' : 'Save connection'}
          </Button>
          <Button onClick={onClose}>Cancel</Button>
        </div>
      </form>
    </Card>
  )
}

/** Tests one connection in its own row: the result stays there until the next test. */
function TestCell({ connection }: { connection: TerraDuckTelConnection }) {
  const test = useTestTerraDuckTelConnection()
  const result = test.data
  return (
    <div className="conn-test">
      <Button size="sm" loading={test.isPending} aria-label={`Test ${connection.name}`} onClick={() => test.mutate(connection.id)}>
        Test
      </Button>
      {result?.ok && (
        <p className="conn-result" data-ok="true">
          {`Version ${result.version}, ${result.workspaces} workspaces visible`}
        </p>
      )}
      {result && !result.ok && (
        <p className="conn-result" data-ok="false" role="alert">
          {result.message || `TerraDuckTel refused the test with ${result.error_code || 'an error'}`}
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

const connectionFields: ListField<TerraDuckTelConnection>[] = [
  { key: 'name', label: 'Name', sort: (connection) => connection.name },
  { key: 'url', label: 'URL', sort: (connection) => connection.url },
  { key: 'label', label: 'Label', values: (connection) => connection.allowed_labels, empty: 'No labels', sort: (connection) => connection.allowed_labels.join(', ') || null },
  { key: 'plan', label: 'Plan timeout', kind: 'duration', sort: (connection) => connection.plan_timeout_seconds },
  { key: 'approval', label: 'Approval timeout', kind: 'duration', sort: (connection) => connection.approval_timeout_seconds },
  { key: 'apply', label: 'Apply timeout', kind: 'duration', sort: (connection) => connection.apply_timeout_seconds },
]

export function TerraDuckTelSection() {
  const connections = useTerraDuckTelConnections()
  const remove = useDeleteTerraDuckTelConnection()
  // The form is keyed by the connection (or "new") so each Edit starts from that connection's values.
  const [form, setForm] = useState<TerraDuckTelConnection | 'new' | null>(null)
  const [deleting, setDeleting] = useState<TerraDuckTelConnection | null>(null)
  const list = useListView({ fields: connectionFields, defaultSort: { key: 'name', direction: 'asc' }, text: (connection: TerraDuckTelConnection) => `${connection.name} ${connection.url}` })
  const all = connections.data?.connections ?? []
  const shown = list.apply(all)

  function confirmDelete() {
    if (deleting) remove.mutate({ id: deleting.id, version: deleting.version })
    setDeleting(null)
  }

  const columns: DataColumn<TerraDuckTelConnection>[] = [
    { key: 'name', header: 'Name', sortKey: 'name', render: (connection) => <span className="conn-name">{connection.name}</span> },
    { key: 'url', header: 'URL', sortKey: 'url', render: (connection) => connection.url },
    { key: 'key', header: 'API key', render: (connection) => <span className="mono">{`tdt_…${connection.key_hint}`}</span> },
    {
      key: 'labels',
      header: 'Allowed labels',
      sortKey: 'label',
      render: (connection) => (connection.allowed_labels.length > 0 ? connection.allowed_labels.join(', ') : 'None'),
    },
    {
      key: 'timeouts',
      header: 'Timeouts',
      sortKey: 'plan',
      render: (connection) =>
        `Plan ${formatDuration(connection.plan_timeout_seconds)}, approval ${formatDuration(connection.approval_timeout_seconds)}, apply ${formatDuration(connection.apply_timeout_seconds)}`,
    },
    { key: 'test', header: 'Test', render: (connection) => <TestCell connection={connection} /> },
    {
      key: 'edit',
      header: 'Edit',
      render: (connection) => (
        <Button size="sm" aria-label={`Edit ${connection.name}`} onClick={() => setForm(connection)}>
          Edit
        </Button>
      ),
    },
    {
      key: 'delete',
      header: 'Delete',
      render: (connection) => (
        <Button size="sm" variant="danger" aria-label={`Delete ${connection.name}`} onClick={() => setDeleting(connection)}>
          Delete
        </Button>
      ),
    },
  ]

  return (
    <>
      <div className="conn-intro">
        <p>
          Steps that plan and apply through TerraDuckTel use these connections. Each one holds an API key, stored encrypted and never
          shown again.
        </p>
        {form === null && (
          <Button variant="primary" onClick={() => setForm('new')}>
            Add connection
          </Button>
        )}
      </div>
      {form !== null && (
        <ConnectionForm key={form === 'new' ? 'new' : form.id} connection={form === 'new' ? undefined : form} onClose={() => setForm(null)} />
      )}
      {remove.error && <Note tone="error">{errorMessage(remove.error)}</Note>}
      {connections.isPending && <Loading />}
      {connections.error && <ErrorState error={connections.error} onRetry={() => void connections.refetch()} />}
      {connections.data && (all.length > 0 || list.filtered) && <FilterBar list={list} rows={all} shown={shown.length} noun={['connection', 'connections']} searchLabel="Search TerraDuckTel connections" />}
      {connections.data && (
        <Card flush>
          <DataTable
            label="TerraDuckTel connections"
            columns={columns}
            rows={shown}
            rowKey={(connection) => connection.id}
            minWidth={1100}
            sorting={list.sorting}
            empty={
              list.filtered ? (
                <EmptyState title="No connections match" />
              ) : (
                <EmptyState title="No TerraDuckTel connections">
                  Connect a TerraDuckTel server so Yumdrake can plan and apply through it.
                </EmptyState>
              )
            }
          />
        </Card>
      )}
      <ConfirmDialog
        open={deleting !== null}
        title={`Delete ${deleting?.name ?? ''}?`}
        body="The stored key is deleted for good. Other connections are not affected."
        confirmLabel="Delete connection"
        danger
        onConfirm={confirmDelete}
        onCancel={() => setDeleting(null)}
      />
    </>
  )
}
