import { useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { errorMessage } from '../../api/client'
import type { Folder, JobSummary, RunSummary } from '../../api/types'
import { can, canSomewhere } from '../../auth/permissions'
import { useMe } from '../../auth/session'
import { Button, Card, DataTable, EmptyState, ErrorState, Icon, Loading, PageHeader, SearchBox, Select, StatusPill, Tag, Time } from '../../ui'
import type { DataColumn } from '../../ui'
import { AddJobForm } from './AddJobForm'
import { NewFolderForm } from './NewFolderForm'
import { useRuns } from '../runs/queries'
import { useFolders, useJobs, useMoveJob } from './queries'
import './jobs.css'

type Row =
  | { kind: 'group'; folder: Folder; count: number }
  | { kind: 'job'; job: JobSummary }
  | { kind: 'empty'; folder: Folder }

/** One step of the path to the open folder. Folders are flat today, so the path has at most one step. */
interface PathStep {
  id: number
  name: string
}

const plural = (count: number, one: string, many: string) => `${count} ${count === 1 ? one : many}`

function Deploys({ job }: { job: JobSummary }) {
  return <>{plural(job.services, 'service', 'services')}</>
}

function Approval({ job }: { job: JobSummary }) {
  if (job.approval_labels.length === 0) {
    return <>None</>
  }
  return (
    <span className="jobs-tags">
      {job.approval_labels.map((label) => (
        <Tag key={label}>{label}</Tag>
      ))}
    </span>
  )
}

/** A small warning triangle after the job name; nothing for a healthy job. */
function ProblemIcon({ job }: { job: JobSummary }) {
  if (job.runnable && job.problem_count === 0) {
    return null
  }
  // Problems are a warning, not a failure: a job with problems may still run its last good version.
  const label = job.problem_count > 0 ? `Has problems (${job.problem_count})` : 'Has problems'
  return (
    <svg className="jobs-warn" role="img" aria-label={label} viewBox="0 0 24 24" width="1em" height="1em" fill="none" stroke="currentColor" strokeWidth="2" strokeLinejoin="round" strokeLinecap="round">
      <title>{label}</title>
      <path d="M12 3 2.5 20h19z" />
      <path d="M12 10v4M12 17.5h.01" />
    </svg>
  )
}

// The most the server returns for one request.
const LAST_RUNS_LIMIT = 100

function LastRun({ run, runsQuery }: { run: RunSummary | undefined; runsQuery: ReturnType<typeof useRuns> }) {
  if (run) {
    return (
      <>
        <StatusPill status={run.state} />
        <div className="jobs-quiet">
          <Time iso={run.started_at ?? run.created_at} />
        </div>
      </>
    )
  }
  if (runsQuery.isError) return <span className="jobs-quiet">Not available</span>
  if (!runsQuery.data) return <span className="jobs-quiet">—</span>
  // A full page means older runs exist that this page did not reach.
  return <span className="jobs-quiet">{runsQuery.data.next_before === null ? 'No runs yet' : 'No recent runs'}</span>
}

function FolderIcon() {
  return (
    <svg className="jobs-tile-icon" width="40" height="40" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinejoin="round" aria-hidden="true">
      <path d="M3 6.5A1.5 1.5 0 0 1 4.5 5h4.2a1.5 1.5 0 0 1 1.1.5L11.2 7h8.3A1.5 1.5 0 0 1 21 8.5v9a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 17.5z" />
    </svg>
  )
}

export function JobsPage() {
  const me = useMe()
  const navigate = useNavigate()
  const jobsQuery = useJobs()
  const foldersQuery = useFolders()
  const move = useMoveJob()
  const [search, setSearch] = useState('')
  const [params, setParams] = useSearchParams()
  const openFolderParam = Number(params.get('folder'))
  const openFolder = (id: number | undefined) => {
    const next = new URLSearchParams(params)
    if (id === undefined) next.delete('folder')
    else next.set('folder', String(id))
    setParams(next)
  }
  const [openForm, setOpenForm] = useState<'job' | 'folder' | null>(null)
  const [moveFailures, setMoveFailures] = useState<Record<number, string>>({})

  // One request for the newest runs of every job; the list is newest first, so the first run seen per job is its last.
  const runsQuery = useRuns({ limit: LAST_RUNS_LIMIT })
  const newestRunByJob = new Map<number, RunSummary>()
  for (const run of runsQuery.data?.runs ?? []) {
    if (!newestRunByJob.has(run.job_source_id)) newestRunByJob.set(run.job_source_id, run)
  }

  const allJobs = jobsQuery.data?.jobs
  const folders = foldersQuery.data?.folders
  const canManage = canSomewhere(me, 'manage_jobs')

  const retry = () => {
    void jobsQuery.refetch()
    void foldersQuery.refetch()
  }

  const header = (lead?: string) => (
    <PageHeader
      title="Jobs"
      lead={lead}
      actions={
        canManage && folders ? (
          <>
            <Button onClick={() => setOpenForm('folder')}>New folder</Button>
            <Button variant="primary" onClick={() => setOpenForm('job')} disabled={folders.length === 0}>
              Add job
            </Button>
          </>
        ) : undefined
      }
    />
  )

  const failure = jobsQuery.error ?? foldersQuery.error
  if (failure) {
    return (
      <div className="page-fit">
        {header()}
        <ErrorState error={failure} onRetry={retry} />
      </div>
    )
  }
  if (!allJobs || !folders) {
    return (
      <div className="page-fit">
        {header()}
        <Loading />
      </div>
    )
  }

  const query = search.trim().toLowerCase()
  const opened = folders.find((folder) => folder.id === openFolderParam)
  const folderId = opened?.id
  // The path to the open folder, from the top. Folders are flat, so every folder is a tile and the open one is marked;
  // with nesting the tiles become the children of the path's last step.
  const path: PathStep[] = opened ? [{ id: opened.id, name: opened.name }] : []
  const tileFolders = folders
  const matches = (job: JobSummary) =>
    (folderId === undefined || job.folder_id === folderId) &&
    (query === '' || `${job.job_id} ${job.title} ${job.folder} ${job.path}`.toLowerCase().includes(query))
  const shown = allJobs.filter(matches)

  const rows: Row[] = []
  if (opened) {
    rows.push(...shown.map((job): Row => ({ kind: 'job', job })))
  } else {
    for (const folder of folders) {
      const inFolder = shown.filter((job) => job.folder_id === folder.id)
      if (query !== '' && inFolder.length === 0) {
        continue
      }
      rows.push({ kind: 'group', folder, count: inFolder.length })
      rows.push(...inFolder.map((job): Row => ({ kind: 'job', job })))
      if (inFolder.length === 0) {
        rows.push({ kind: 'empty', folder })
      }
    }
  }
  const openIsEmpty = opened !== undefined && !allJobs.some((job) => job.folder_id === opened.id)

  const moveJob = (job: JobSummary, folder: Folder) => {
    setMoveFailures((current) => {
      const rest = { ...current }
      delete rest[job.id]
      return rest
    })
    move.mutate(
      { job, folder },
      {
        onError: (error) => setMoveFailures((current) => ({ ...current, [job.id]: errorMessage(error) })),
      },
    )
  }

  const columns: DataColumn<Row>[] = [
    {
      key: 'job',
      header: 'Job',
      render: (row) => {
        if (row.kind === 'group') {
          return (
            <div className="jobs-group">
              <Icon name="folder" />
              <span>{row.folder.name}</span>
              <span className="jobs-count">{plural(row.count, 'job', 'jobs')}</span>
            </div>
          )
        }
        if (row.kind === 'empty') {
          return <span className="jobs-quiet">No jobs in this folder yet</span>
        }
        const { job } = row
        return (
          <>
            <Link to={`/jobs/${job.id}`}>{job.title || job.path}</Link> <ProblemIcon job={job} />
            <div className="mono jobs-quiet">{job.job_id || `${job.repo} on ${job.branch}`}</div>
          </>
        )
      },
    },
    { key: 'deploys', header: 'Deploys', render: (row) => (row.kind === 'job' ? <Deploys job={row.job} /> : null) },
    { key: 'approval', header: 'Approval', render: (row) => (row.kind === 'job' ? <Approval job={row.job} /> : null) },
    { key: 'last', header: 'Last run', render: (row) => (row.kind === 'job' ? <LastRun run={newestRunByJob.get(row.job.id)} runsQuery={runsQuery} /> : null) },
  ]
  if (canManage) {
    columns.push({
      key: 'folder',
      header: 'Folder',
      render: (row) => {
        if (row.kind !== 'job') {
          return null
        }
        const { job } = row
        if (!can(me, 'manage_jobs', { folderId: job.folder_id })) {
          return null
        }
        return (
          <>
            <Select
              size="sm"
              aria-label={`Folder for ${job.title || job.path}`}
              value={job.folder_id}
              onChange={(event) => {
                const target = folders.find((folder) => folder.id === Number(event.target.value))
                if (target) {
                  moveJob(job, target)
                }
              }}
            >
              {folders.map((folder) => (
                <option key={folder.id} value={folder.id}>
                  {folder.name}
                </option>
              ))}
            </Select>
            {moveFailures[job.id] && (
              <p className="jobs-move-error" role="alert">
                We could not move this job. {moveFailures[job.id]}
              </p>
            )}
          </>
        )
      },
    })
  }

  const lead = `${plural(allJobs.length, 'job', 'jobs')} in ${plural(folders.length, 'folder', 'folders')}. Each job has its own page, built from its YAML.`

  if (allJobs.length === 0 && folders.length === 0) {
    return (
      <div className="page-fit">
        {header()}
        {canManage && openForm === 'folder' && (
          <NewFolderForm
            onCreated={(folder) => {
              openFolder(folder.id)
              setOpenForm(null)
            }}
            onCancel={() => setOpenForm(null)}
          />
        )}
        <EmptyState title="No jobs yet">
          {canManage ? 'Create a folder, then add a job from a YAML file in GitHub.' : 'Ask someone who manages jobs to add the first one.'}
        </EmptyState>
      </div>
    )
  }

  return (
    <div className="page-fit jobs-page">
      {header(lead)}
      {canManage && openForm === 'folder' && (
        <NewFolderForm
          onCreated={(folder) => {
            setSearch('')
            openFolder(folder.id)
            setOpenForm(null)
          }}
          onCancel={() => setOpenForm(null)}
        />
      )}
      {canManage && openForm === 'job' && (
        <AddJobForm
          folders={folders}
          initialFolderId={folderId ?? folders[0]?.id ?? 0}
          onAdded={(job) => navigate(`/jobs/${job.id}`)}
          onCancel={() => setOpenForm(null)}
        />
      )}
      <div className="jobs-tiles" role="group" aria-label="Folders">
        {tileFolders.map((folder) => {
          const count = allJobs.filter((job) => job.folder_id === folder.id).length
          return (
            <button
              key={folder.id}
              type="button"
              className="jobs-tile"
              aria-label={`${folder.name}, ${plural(count, 'job', 'jobs')}`}
              aria-current={folder.id === folderId ? 'true' : undefined}
              onClick={() => openFolder(folder.id)}
            >
              <FolderIcon />
              <span className="jobs-tile-name">{folder.name}</span>
              <span className="jobs-count">{plural(count, 'job', 'jobs')}</span>
            </button>
          )
        })}
      </div>
      <div className="jobs-toolbar">
        <SearchBox label="Find a job" value={search} onChange={setSearch} />
      </div>
      <h2 className="jobs-path">
        {path.length === 0 ? (
          'Jobs'
        ) : (
          <>
            <Link to="/jobs">Jobs</Link>
            {path.map((step) => (
              <span key={step.id}>
                {' / '}
                {step.name}
              </span>
            ))}
          </>
        )}
      </h2>
      <Card flush className="jobs-table-card">
        <DataTable
          className="jobs-table-body"
          label="Jobs"
          columns={columns}
          rows={rows}
          minWidth={880}
          rowKey={(row) => (row.kind === 'job' ? `job-${row.job.id}` : `${row.kind}-${row.folder.id}`)}
          rowKind={(row) => (row.kind === 'group' ? 'group' : undefined)}
          empty={
            openIsEmpty ? (
              <p className="jobs-no-match">No jobs in this folder yet</p>
            ) : (
              <div className="jobs-no-match">
                <p>No job matches your search</p>
                <p className="jobs-quiet">Clear the search or pick another folder to see more jobs.</p>
              </div>
            )
          }
        />
      </Card>
    </div>
  )
}
