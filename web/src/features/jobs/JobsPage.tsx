import { useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import type { Folder, JobSummary, RunSummary } from '../../api/types'
import { canSomewhere } from '../../auth/permissions'
import { useMe } from '../../auth/session'
import { Button, Card, Checkbox, DataTable, EmptyState, ErrorState, Icon, Loading, Note, PageHeader, SearchBox, Tag, Time } from '../../ui'
import type { DataColumn } from '../../ui'
import { RunStatusPill } from '../runs/RunStatusPill'
import { AddJobForm } from './AddJobForm'
import { findFolderByPath, folderAddress, jobAddress, jobFolderText, subtreeIds, trailTo } from './folderPaths'
import { useRuns } from '../runs/queries'
import { useFolders, useJobs } from './queries'
import './jobs.css'

/** A group row is one folder path ("" for jobs whose first good sync has not set a folder yet). */
type Row = { kind: 'group'; path: string; count: number } | { kind: 'job'; job: JobSummary }

const NO_FOLDER = 'No folder yet'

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
        <RunStatusPill run={run} />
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
  const [search, setSearch] = useState('')
  const [includeSubfolders, setIncludeSubfolders] = useState(false)
  const [params] = useSearchParams()
  const folderParam = params.get('folder') ?? ''
  const openFolder = (folder: Folder | undefined) => navigate(folder === undefined ? '/jobs' : folderAddress(folder))
  const [addingJob, setAddingJob] = useState(false)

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
        canManage ? (
          <Button variant="primary" onClick={() => setAddingJob(true)}>
            Add job
          </Button>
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
  const opened = findFolderByPath(folders, folderParam)
  // The path to the open folder, from the top; the tiles are the folders one level below its last step.
  const trail = trailTo(folders, opened)
  const tileFolders = folders.filter((folder) => folder.parent_id === (opened?.id ?? null) && folder.job_count_total > 0)
  const inScope = opened ? subtreeIds(folders, opened) : undefined
  const inOpenFolder = (job: JobSummary) =>
    opened === undefined || (includeSubfolders && inScope ? inScope.has(job.folder_id) : job.folder_id === opened.id)
  const matches = (job: JobSummary) =>
    inOpenFolder(job) && (query === '' || `${job.job_id} ${job.title} ${job.folder} ${job.path}`.toLowerCase().includes(query))
  const shown = allJobs.filter(matches)

  // Grouped by full folder path with no folder open, or with subfolders included; a single folder's own jobs have no groups.
  const grouped = opened === undefined || includeSubfolders
  const rows: Row[] = []
  if (grouped) {
    const paths = Array.from(new Set(shown.map((job) => job.folder_id === 0 ? '' : job.folder)))
    paths.sort((a, b) => (a === '' ? 1 : b === '' ? -1 : a.localeCompare(b)))
    for (const path of paths) {
      const inPath = shown.filter((job) => (job.folder_id === 0 ? '' : job.folder) === path)
      rows.push({ kind: 'group', path, count: inPath.length })
      rows.push(...inPath.map((job): Row => ({ kind: 'job', job })))
    }
  } else {
    rows.push(...shown.map((job): Row => ({ kind: 'job', job })))
  }
  const openIsEmpty = opened !== undefined && !allJobs.some((job) => inOpenFolder(job))

  const columns: DataColumn<Row>[] = [
    {
      key: 'job',
      header: 'Job',
      render: (row) => {
        if (row.kind === 'group') {
          return (
            <div className="jobs-group">
              <Icon name="folder" />
              <span>{row.path === '' ? NO_FOLDER : jobFolderText(row.path)}</span>
              <span className="jobs-count">{plural(row.count, 'job', 'jobs')}</span>
            </div>
          )
        }
        const { job } = row
        return (
          <>
            {job.job_id === '' ? (
              // A file registered before jobs had to name themselves: it has no address, so no page.
              <span>{job.title || job.path}</span>
            ) : (
              <Link to={jobAddress(job.job_id)}>{job.title || job.path}</Link>
            )}{' '}
            <ProblemIcon job={job} />
            <div className="mono jobs-quiet">{job.job_id || `${job.repo} on ${job.branch}`}</div>
          </>
        )
      },
    },
    { key: 'deploys', header: 'Deploys', render: (row) => (row.kind === 'job' ? <Deploys job={row.job} /> : null) },
    { key: 'approval', header: 'Approval', render: (row) => (row.kind === 'job' ? <Approval job={row.job} /> : null) },
    { key: 'last', header: 'Last run', render: (row) => (row.kind === 'job' ? <LastRun run={newestRunByJob.get(row.job.id)} runsQuery={runsQuery} /> : null) },
  ]

  const lead = `${plural(allJobs.length, 'job', 'jobs')} in ${plural(folders.length, 'folder', 'folders')}. Each job has its own page, built from its YAML.`

  const addForm = canManage && addingJob && (
    <AddJobForm onAdded={(job) => navigate(jobAddress(job.job_id))} onCancel={() => setAddingJob(false)} />
  )

  if (allJobs.length === 0) {
    return (
      <div className="page-fit">
        {header()}
        {addForm}
        <EmptyState title="No jobs yet">
          {canManage
            ? "Add a job from a YAML file in GitHub. The job's folder comes from the folder line in its YAML."
            : 'Ask someone who manages jobs to add the first one.'}
        </EmptyState>
      </div>
    )
  }

  return (
    <div className="page-fit jobs-page">
      {header(lead)}
      {addForm}
      <div className="jobs-tiles" role="group" aria-label="Folders">
        {tileFolders.map((folder) => (
          <button
            key={folder.id}
            type="button"
            className="jobs-tile"
            aria-label={`${folder.name}, ${plural(folder.job_count_total, 'job', 'jobs')}`}
            onClick={() => openFolder(folder)}
          >
            <FolderIcon />
            <span className="jobs-tile-name">{folder.name}</span>
            <span className="jobs-count">{plural(folder.job_count_total, 'job', 'jobs')}</span>
          </button>
        ))}
      </div>
      <div className="jobs-toolbar">
        <SearchBox label="Find a job" value={search} onChange={setSearch} />
        {opened && <Checkbox label="Include subfolders" checked={includeSubfolders} onChange={(event) => setIncludeSubfolders(event.target.checked)} />}
      </div>
      <h2 className="jobs-path">
        <Link to="/jobs">Jobs</Link>
        {trail.map((step) => (
          <span key={step.id}>
            {' / '}
            <Link to={folderAddress(step)}>{step.name}</Link>
          </span>
        ))}
      </h2>
      {folderParam !== '' && opened === undefined && (
        <Note tone="warning">{`There is no folder “${folderParam}”, so every job is shown.`}</Note>
      )}
      <Card flush className="jobs-table-card">
        <DataTable
          className="jobs-table-body"
          label="Jobs"
          columns={columns}
          rows={rows}
          minWidth={880}
          rowKey={(row) => (row.kind === 'job' ? `job-${row.job.id}` : `group-${row.path}`)}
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
