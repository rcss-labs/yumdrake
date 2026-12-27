import { useState } from 'react'
import type { FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import type { ApiError } from '../../api/error'
import type { HelmCluster, HelmRepository, HelmSettings } from '../../api/types'
import { Button, Card, ConfirmDialog, DataTable, EmptyState, ErrorState, Field, FilterBar, Loading, Note, TextInput, Time, useListView } from '../../ui'
import type { ListField } from '../../ui'
import type { DataColumn } from '../../ui'
import { useHelmSettings, useSaveHelmSettings } from '../settings/queries'
import type { HelmSettingsInput } from '../settings/queries'
import { useCreateHelmRepository, useDeleteHelmRepository, useHelmRepositories, useUpdateHelmRepository } from './helmQueries'
import './connections.css'

const secondsPerMinute = 60

/** The same rule as the server: an exact version, three numbers. */
const exactVersion = /^\d+\.\d+\.\d+$/

/** A cluster row of the form; id keeps React's key stable while rows are added and removed. */
interface ClusterRow extends HelmCluster {
  id: number
}

function HelmSettingsForm({ settings }: { settings: HelmSettings }) {
  const save = useSaveHelmSettings()
  const [image, setImage] = useState(settings.image)
  const [helmVersion, setHelmVersion] = useState(settings.helm_version)
  const [diffVersion, setDiffVersion] = useState(settings.diff_version)
  const [kubectlVersion, setKubectlVersion] = useState(settings.kubectl_version)
  const [rows, setRows] = useState<ClusterRow[]>(() => settings.clusters.map((cluster, id) => ({ id, ...cluster })))
  const [nextId, setNextId] = useState(settings.clusters.length)
  const [diffMinutes, setDiffMinutes] = useState(String(settings.diff_timeout_seconds / secondsPerMinute))
  const [approvalMinutes, setApprovalMinutes] = useState(String(settings.approval_timeout_seconds / secondsPerMinute))
  const [helmMinutes, setHelmMinutes] = useState(String(settings.helm_timeout_seconds / secondsPerMinute))
  const [error, setError] = useState('')
  const [saved, setSaved] = useState(false)

  function changeRow(id: number, field: keyof HelmCluster, value: string) {
    setRows(rows.map((row) => (row.id === id ? { ...row, [field]: value } : row)))
  }

  function addRow() {
    setRows([...rows, { id: nextId, run_location: '', cluster: '' }])
    setNextId(nextId + 1)
  }

  async function submit(event: FormEvent) {
    event.preventDefault()
    setError('')
    setSaved(false)
    if (kubectlVersion.trim() !== '' && !exactVersion.test(kubectlVersion.trim())) {
      setError('The kubectl version must be exact, for example 1.31.2.')
      return
    }
    const body: HelmSettingsInput = {
      image: image.trim(),
      helm_version: helmVersion.trim(),
      diff_version: diffVersion.trim(),
      kubectl_version: kubectlVersion.trim(),
      clusters: rows.map((row) => ({ run_location: row.run_location.trim(), cluster: row.cluster.trim() })),
      diff_timeout_seconds: Math.round(Number(diffMinutes) * secondsPerMinute),
      approval_timeout_seconds: Math.round(Number(approvalMinutes) * secondsPerMinute),
      helm_timeout_seconds: Math.round(Number(helmMinutes) * secondsPerMinute),
    }
    try {
      await save.mutateAsync(body)
      setSaved(true)
    } catch (failure) {
      setError(errorMessage(failure))
    }
  }

  return (
    <form className="conn-form" onSubmit={(event) => void submit(event)} noValidate>
      <Field label="Image" hint="Helm, the helm-diff plugin and the AWS CLI, pinned by digest: repository@sha256:…">
        <TextInput value={image} autoComplete="off" spellCheck={false} onChange={(event) => setImage(event.target.value)} />
      </Field>
      {image.trim() === '' && <Note tone="warning">Helm steps fail their plan until an image is set.</Note>}
      <div className="conn-grid">
        <Field label="Helm version" hint="The exact version, for example 3.16.2">
          <TextInput autoComplete="off" spellCheck={false} value={helmVersion} onChange={(event) => setHelmVersion(event.target.value)} />
        </Field>
        <Field label="helm-diff version" hint="The exact plugin version, for example 3.9.11">
          <TextInput autoComplete="off" spellCheck={false} value={diffVersion} onChange={(event) => setDiffVersion(event.target.value)} />
        </Field>
        <Field
          label="kubectl version"
          hint="Optional. The exact version, for example 1.31.2. The k8s-* steps use the same image and clusters and need it; without it they fail their plan."
        >
          <TextInput autoComplete="off" spellCheck={false} value={kubectlVersion} onChange={(event) => setKubectlVersion(event.target.value)} />
        </Field>
      </div>
      <div className="ui-field">
        <span className="ui-field-label">Clusters</span>
        <p className="conn-hint">Each run location may name only the clusters listed for it. For helm steps, its task role needs an EKS access entry on each. eks-nodegroup and eks-addon steps use the same clusters but need no access entry: they call EKS with the deployment role.</p>
        {rows.map((row) => (
          <div className="conn-grid" key={row.id}>
            <Field label="Run location">
              <TextInput autoComplete="off" value={row.run_location} onChange={(event) => changeRow(row.id, 'run_location', event.target.value)} />
            </Field>
            <Field label="Cluster">
              <TextInput autoComplete="off" value={row.cluster} onChange={(event) => changeRow(row.id, 'cluster', event.target.value)} />
            </Field>
            <Button
              size="sm"
              variant="danger"
              aria-label={row.cluster.trim() === '' ? 'Remove this cluster row' : `Remove cluster ${row.cluster}`}
              onClick={() => setRows(rows.filter((candidate) => candidate.id !== row.id))}
            >
              Remove
            </Button>
          </div>
        ))}
        <div className="conn-actions">
          <Button size="sm" onClick={addRow}>
            Add cluster
          </Button>
        </div>
      </div>
      <div className="conn-grid">
        <Field label="Diff timeout" hint="Minutes, 1 to 360">
          <TextInput type="number" min={1} max={360} value={diffMinutes} onChange={(event) => setDiffMinutes(event.target.value)} />
        </Field>
        <Field label="Approval timeout" hint="Minutes, 5 to 10080">
          <TextInput type="number" min={5} max={10080} value={approvalMinutes} onChange={(event) => setApprovalMinutes(event.target.value)} />
        </Field>
        <Field label="Helm timeout" hint="Minutes, 1 to 360">
          <TextInput type="number" min={1} max={360} value={helmMinutes} onChange={(event) => setHelmMinutes(event.target.value)} />
        </Field>
      </div>
      {settings.updated_at && (
        <p className="conn-hint">
          Last changed {settings.updated_by && `by ${settings.updated_by} `}at <Time iso={settings.updated_at} />
        </p>
      )}
      {saved && <p className="conn-saved" role="status">Settings saved</p>}
      {error && <Note tone="error">{error}</Note>}
      <div className="conn-actions">
        <Button type="submit" variant="primary" loading={save.isPending}>
          Save
        </Button>
      </div>
    </form>
  )
}

function HelmSettingsCard() {
  const settings = useHelmSettings()
  if (settings.isPending) return <Loading />
  if (settings.error) return <ErrorState error={settings.error} onRetry={() => void settings.refetch()} />
  return (
    <Card>
      <HelmSettingsForm settings={settings.data} />
    </Card>
  )
}

/** Adds a repository, or edits one: the password is write-only, so an edit with it left empty keeps the stored one. */
function RepositoryForm({ repository, onClose }: { repository?: HelmRepository; onClose: () => void }) {
  const create = useCreateHelmRepository()
  const update = useUpdateHelmRepository()
  const [name, setName] = useState('')
  const [url, setUrl] = useState(repository?.url ?? '')
  const [username, setUsername] = useState(repository?.username ?? '')
  const [password, setPassword] = useState('')
  const [error, setError] = useState<ApiError | null>(null)

  async function submit(event: FormEvent) {
    event.preventDefault()
    const sentPassword = password
    // The password never stays in the form, whatever the result.
    setPassword('')
    setError(null)
    try {
      if (repository) {
        await update.mutateAsync({
          id: repository.id,
          request: { version: repository.version, url: url.trim(), username: username.trim(), ...(sentPassword !== '' ? { password: sentPassword } : {}) },
        })
      } else {
        await create.mutateAsync({ name: name.trim(), url: url.trim(), username: username.trim(), password: sentPassword })
      }
      onClose()
    } catch (failure) {
      setError(failure as ApiError)
    } finally {
      // The request body holds the password: do not leave it in the mutation cache.
      create.reset()
      update.reset()
    }
  }

  const pending = create.isPending || update.isPending

  return (
    <Card>
      <form className="conn-form" onSubmit={(event) => void submit(event)} noValidate>
        <h2>{repository ? `Edit ${repository.name}` : 'Add Helm repository'}</h2>
        <div className="conn-grid">
          <Field label="Name" hint={repository ? 'It cannot change. For another repository, add a new one.' : 'Lower-case letters, digits and hyphens.'}>
            <TextInput
              autoComplete="off"
              readOnly={repository !== undefined}
              value={repository ? repository.name : name}
              onChange={(event) => setName(event.target.value)}
            />
          </Field>
          <Field label="URL" hint="https://… for a chart repository, oci://host/path for a registry">
            <TextInput autoComplete="off" spellCheck={false} value={url} onChange={(event) => setUrl(event.target.value)} />
          </Field>
        </div>
        <div className="conn-grid">
          <Field label="Username">
            <TextInput autoComplete="off" value={username} onChange={(event) => setUsername(event.target.value)} />
          </Field>
          <Field
            label="Password"
            hint={
              repository
                ? repository.password_hint === ''
                  ? 'Stored encrypted.'
                  : `Stored encrypted. Shown as ••••${repository.password_hint}.`
                : 'Stored encrypted and never shown again.'
            }
          >
            <TextInput
              type="password"
              autoComplete="new-password"
              placeholder={repository ? 'Leave empty to keep the stored password; required when the URL changes' : undefined}
              value={password}
              onChange={(event) => setPassword(event.target.value)}
            />
          </Field>
        </div>
        {error && (
          <p className="conn-error" role="alert">
            {error.message}
          </p>
        )}
        <div className="conn-actions">
          <Button type="submit" variant="primary" loading={pending}>
            {repository ? 'Save changes' : 'Save repository'}
          </Button>
          <Button onClick={onClose}>Cancel</Button>
        </div>
      </form>
    </Card>
  )
}

const repositoryFields: ListField<HelmRepository>[] = [
  { key: 'name', label: 'Name', sort: (repository) => repository.name },
  {
    key: 'type',
    label: 'Type',
    values: (repository) => (repository.url.startsWith('oci://') ? 'oci' : 'classic'),
    valueLabel: (value) => (value === 'oci' ? 'OCI registry' : 'Chart repository'),
    sort: (repository) => (repository.url.startsWith('oci://') ? 1 : 0),
  },
  { key: 'url', label: 'URL', sort: (repository) => repository.url },
  { key: 'username', label: 'Username', values: (repository) => repository.username, empty: 'No login', sort: (repository) => repository.username || null },
]

function RepositoriesCard() {
  const repositories = useHelmRepositories()
  const remove = useDeleteHelmRepository()
  // The form is keyed by the repository (or "new") so each Edit starts from that repository's values.
  const [form, setForm] = useState<HelmRepository | 'new' | null>(null)
  const [deleting, setDeleting] = useState<HelmRepository | null>(null)
  const list = useListView({ fields: repositoryFields, defaultSort: { key: 'name', direction: 'asc' }, text: (repository: HelmRepository) => `${repository.name} ${repository.url}` })
  const all = repositories.data?.repositories ?? []
  const shown = list.apply(all)

  function confirmDelete() {
    if (deleting) remove.mutate(deleting.id)
    setDeleting(null)
  }

  const columns: DataColumn<HelmRepository>[] = [
    { key: 'name', header: 'Name', sortKey: 'name', render: (repository) => <span className="conn-name">{repository.name}</span> },
    { key: 'url', header: 'URL', sortKey: 'url', render: (repository) => repository.url },
    { key: 'username', header: 'Username', sortKey: 'username', render: (repository) => repository.username },
    {
      key: 'password',
      header: 'Password',
      render: (repository) =>
        repository.password_hint === '' ? 'Set' : <span className="mono">{`••••${repository.password_hint}`}</span>,
    },
    {
      key: 'edit',
      header: 'Edit',
      render: (repository) => (
        <Button size="sm" aria-label={`Edit ${repository.name}`} onClick={() => setForm(repository)}>
          Edit
        </Button>
      ),
    },
    {
      key: 'delete',
      header: 'Delete',
      render: (repository) => (
        <Button size="sm" variant="danger" aria-label={`Delete ${repository.name}`} onClick={() => setDeleting(repository)}>
          Delete
        </Button>
      ),
    },
  ]

  return (
    <>
      <div className="conn-intro">
        <p>
          Private chart repositories and registries that Helm steps log in to. Each password is stored encrypted and never shown again.
        </p>
        {form === null && (
          <Button variant="primary" onClick={() => setForm('new')}>
            Add repository
          </Button>
        )}
      </div>
      {form !== null && (
        <RepositoryForm key={form === 'new' ? 'new' : form.id} repository={form === 'new' ? undefined : form} onClose={() => setForm(null)} />
      )}
      {remove.error && <Note tone="error">{errorMessage(remove.error)}</Note>}
      {repositories.isPending && <Loading />}
      {repositories.error && <ErrorState error={repositories.error} onRetry={() => void repositories.refetch()} />}
      {repositories.data && (all.length > 0 || list.filtered) && <FilterBar list={list} rows={all} shown={shown.length} noun={['repository', 'repositories']} searchLabel="Search Helm repositories" />}
      {repositories.data && (
        <Card flush>
          <DataTable
            label="Helm repositories"
            columns={columns}
            rows={shown}
            rowKey={(repository) => repository.id}
            minWidth={900}
            sorting={list.sorting}
            empty={
              list.filtered ? (
                <EmptyState title="No repositories match" />
              ) : (
                <EmptyState title="No Helm repositories">Add a private chart repository or registry that Helm steps pull charts from.</EmptyState>
              )
            }
          />
        </Card>
      )}
      <ConfirmDialog
        open={deleting !== null}
        title={`Delete ${deleting?.name ?? ''}?`}
        body="The stored password is deleted for good. Steps whose chart is in this repository will pull it without a login, which fails for a private repository."
        confirmLabel="Delete repository"
        danger
        onConfirm={confirmDelete}
        onCancel={() => setDeleting(null)}
      />
    </>
  )
}

export function HelmSection() {
  return (
    <>
      <div className="conn-intro">
        <p>
          What the helm-* and k8s-* steps may use: the image they run in, the versions of Helm, its diff plugin and kubectl, the
          clusters each run location may name and their timeouts. The clusters and the approval timeout also apply to eks-nodegroup and
          eks-addon steps, which need no EKS access entry because they call EKS with the deployment role. Steps hold no credentials of
          their own.
        </p>
      </div>
      <HelmSettingsCard />
      <RepositoriesCard />
    </>
  )
}
