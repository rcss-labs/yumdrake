import { useState } from 'react'
import type { FormEvent } from 'react'
import type { Inventory, InventorySource, JobSummary } from '../../api/types'
import { Button, Card, DataTable, EmptyState, ErrorState, Field, FilterBar, Loading, Note, ProblemList, TextInput, useListView } from '../../ui'
import type { DataColumn, ListField } from '../../ui'
import { fieldForMessage, useInventory, useInventorySource, useJobSources, useSaveInventorySource } from './connectionsQueries'
import './connections.css'

const sourceFields = ['repo', 'branch', 'path'] as const

/** What the save found when it read the repository again. */
function SaveResult({ result }: { result: Inventory }) {
  if (result.sync_error !== '') {
    return <Note tone="error">{`Saved, but the repository could not be read: ${result.sync_error}. The previous inventory stays in use.`}</Note>
  }
  if (result.rejected) {
    return (
      <Note tone="warning">
        <div className="conn-saved">
          <p>{`Saved, but commit ${result.rejected.commit.slice(0, 12)} has problems, so the last good version stays in use.`}</p>
          <ProblemList problems={result.rejected.problems} />
        </div>
      </Note>
    )
  }
  return (
    <Note>
      {result.commit === ''
        ? 'Saved. Yumdrake re-read the repository.'
        : `Saved. Yumdrake re-read the repository; the active commit is ${result.commit.slice(0, 12)}.`}
    </Note>
  )
}

function InventorySourceForm({ stored }: { stored: InventorySource }) {
  const inventory = useInventory()
  const save = useSaveInventorySource()
  const [repo, setRepo] = useState(stored.repo)
  const [branch, setBranch] = useState(stored.branch)
  const [path, setPath] = useState(stored.path)

  const error = save.error
  const failedField = error ? fieldForMessage(error.message, sourceFields) : undefined
  const messageFor = (field: (typeof sourceFields)[number]) => (error && failedField === field ? error.message : undefined)

  function submit(event: FormEvent) {
    event.preventDefault()
    save.mutate({ repo: repo.trim(), branch: branch.trim(), path: path.trim() })
  }

  return (
    <Card>
      <form className="conn-form" onSubmit={submit} noValidate>
        <div>
          <h2>Inventory source</h2>
          <p className="conn-hint">
            Yumdrake reads <span className="mono">accounts.yaml</span> and <span className="mono">services/*.yaml</span> under this path.
            Saving replaces the current inventory source and reads it again.
          </p>
        </div>
        {inventory.data && (
          <p className="conn-hint">
            {inventory.data.commit === ''
              ? 'No inventory commit is active yet.'
              : `Active inventory commit: ${inventory.data.commit.slice(0, 12)}`}
          </p>
        )}
        <div className="conn-grid">
          <Field label="Repository" error={messageFor('repo')}>
            <TextInput className="mono" placeholder="example-org/deploy-config" autoComplete="off" value={repo} onChange={(event) => setRepo(event.target.value)} />
          </Field>
          <Field label="Branch" error={messageFor('branch')}>
            <TextInput className="mono" placeholder="main" autoComplete="off" value={branch} onChange={(event) => setBranch(event.target.value)} />
          </Field>
          <Field label="Path" error={messageFor('path')}>
            <TextInput className="mono" placeholder="inventory" autoComplete="off" value={path} onChange={(event) => setPath(event.target.value)} />
          </Field>
        </div>
        {error && !failedField && (
          <p className="conn-error" role="alert">
            {error.message}
          </p>
        )}
        <div className="conn-actions">
          <Button type="submit" variant="primary" loading={save.isPending}>
            Save and re-read
          </Button>
        </div>
        {save.data && <SaveResult result={save.data} />}
      </form>
    </Card>
  )
}

function StoredInventorySource() {
  const stored = useInventorySource()
  if (stored.isPending) {
    return (
      <Card>
        <Loading />
      </Card>
    )
  }
  // A failed background refetch keeps the cached source, so the form (and what was typed) stays.
  if (!stored.data) {
    return (
      <Card>
        <ErrorState error={stored.error} onRetry={() => void stored.refetch()} />
      </Card>
    )
  }
  return <InventorySourceForm stored={stored.data} />
}

// The server lists job sources in the order they were added; "Order added" keeps that order as the default.
const jobFields: ListField<JobSummary>[] = [
  { key: 'added', label: 'Order added', kind: 'order', sort: (job) => job.id },
  { key: 'title', label: 'Job', sort: (job) => job.title },
  { key: 'repo', label: 'Repository', values: (job) => job.repo, sort: (job) => job.repo },
  { key: 'branch', label: 'Branch', values: (job) => job.branch, sort: (job) => job.branch },
  { key: 'path', label: 'Path', sort: (job) => job.path },
  { key: 'folder', label: 'Folder', values: (job) => job.folder, empty: 'No folder', sort: (job) => job.folder || null },
]

const jobColumns: DataColumn<JobSummary>[] = [
  { key: 'title', header: 'Job', sortKey: 'title', render: (job) => job.title },
  { key: 'repo', header: 'Repository', sortKey: 'repo', render: (job) => <span className="mono">{job.repo}</span> },
  { key: 'branch', header: 'Branch', sortKey: 'branch', render: (job) => <span className="mono">{job.branch}</span> },
  { key: 'path', header: 'Path', sortKey: 'path', render: (job) => <span className="mono">{job.path}</span> },
]

function JobSources() {
  const jobs = useJobSources()
  const list = useListView({ fields: jobFields, defaultSort: { key: 'added', direction: 'asc' }, text: (job: JobSummary) => `${job.title} ${job.job_id} ${job.path}` })
  const all = jobs.data?.jobs ?? []
  const shown = list.apply(all)
  return (
    <Card flush>
      <div className="conn-title">
        <h2>Job sources</h2>
        <p>Each job points at its own YAML file. Add jobs from the Jobs page.</p>
      </div>
      {jobs.isPending && <Loading />}
      {jobs.error && <ErrorState error={jobs.error} onRetry={() => void jobs.refetch()} />}
      {jobs.data && (all.length > 0 || list.filtered) && <FilterBar list={list} rows={all} shown={shown.length} noun={['job', 'jobs']} searchLabel="Search job sources" />}
      {jobs.data && (
        <DataTable
          label="Job sources"
          columns={jobColumns}
          rows={shown}
          rowKey={(job) => job.id}
          minWidth={640}
          sorting={list.sorting}
          empty={
            list.filtered ? (
              <EmptyState title="No jobs match" />
            ) : (
              <EmptyState title="No jobs have a source yet">Register a job on the Jobs page and its source appears here.</EmptyState>
            )
          }
        />
      )}
    </Card>
  )
}

export function SourcesSection() {
  return (
    <>
      <StoredInventorySource />
      <JobSources />
    </>
  )
}
