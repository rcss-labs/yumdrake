import { useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import type { Folder, JobSummary, RunSummary } from '../../api/types'
import { canSomewhere } from '../../auth/permissions'
import { useMe } from '../../auth/session'
import { Button, Card, Checkbox, DataTable, EmptyState, ErrorState, Icon, Loading, Note, PageHeader, SearchBox, Segmented, Tag, Time } from '../../ui'
import type { DataColumn } from '../../ui'
import { RunStatusPill } from '../runs/RunStatusPill'
import { AddJobForm } from './AddJobForm'
import { findFolderByPath, folderAddress, jobAddress, jobFolderText, subtreeIds, trailTo } from './folderPaths'
import { useRuns } from '../runs/queries'
import { useFolders, useJobs } from './queries'
import './jobs.css'

/** A group row is one folder path ("" for jobs whose first good sync has not set a folder yet). */
type Row = { kind: 'group'; path: string; count: number; open: boolean } | { kind: 'job'; job: JobSummary }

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

/** A small rounded square in a pale accent tint with a play triangle: what a card runs. */
function RunMark() {
  return (
    <span className="jobs-card-mark" aria-hidden="true">
      <svg width="12" height="12" viewBox="0 0 24 24" fill="currentColor">
        <path d="M7 4.5v15l12-7.5z" />
      </svg>
    </span>
  )
}

function LockIcon() {
  return (
    <svg className="jobs-card-lock" width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <rect x="5" y="11" width="14" height="9" rx="2" />
      <path d="M8 11V8a4 4 0 0 1 8 0v3" />
    </svg>
  )
}

function Chevron({ open }: { open: boolean }) {
  return (
    <svg className="jobs-chevron" data-open={open} width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="m9 6 6 6-6 6" />
    </svg>
  )
}

type ViewMode = 'table' | 'tiles'

/** A job as a card: what it is, what it needs, when it last ran, and a way to run it. */
function JobCard({ job, run, runsQuery }: { job: JobSummary; run: RunSummary | undefined; runsQuery: ReturnType<typeof useRuns> }) {
  const name = job.title || job.path
  const labels = job.approval_labels.join(', ')
  return (
    <article className="jobs-card" aria-label={name}>
      <div className="jobs-card-head">
        <RunMark />
        <div className="jobs-card-title">
          <div>
            {job.job_id === '' ? (
              // A file registered before jobs had to name themselves: it has no address, so no page.
              <span className="jobs-card-name">{name}</span>
            ) : (
              <Link className="jobs-card-name" to={jobAddress(job.job_id)}>
                {name}
              </Link>
            )}{' '}
            <ProblemIcon job={job} />
          </div>
          <div className="mono jobs-quiet">{job.job_id || `${job.repo} on ${job.branch}`}</div>
        </div>
      </div>
      {job.approval_labels.length > 0 && (
        <span className="jobs-tags">
          {job.approval_labels.map((label) => (
            <Tag key={label} title={`Runs in ${labels} wait for an approval`}>
              <LockIcon /> {label}
            </Tag>
          ))}
        </span>
      )}
      <div className="jobs-card-deploys">Deploys {plural(job.services, 'service', 'services')}</div>
      <div className="jobs-card-foot">
        <div className="jobs-card-last">
          <LastRun run={run} runsQuery={runsQuery} />
        </div>
        {job.job_id !== '' && job.runnable && (
          <Link className="ui-btn ui-btn-sm" to={`${jobAddress(job.job_id)}?tab=run`}>
            Run
          </Link>
        )}
      </div>
    </article>
  )
}

export function JobsPage() {
  const me = useMe()
  const navigate = useNavigate()
  const jobsQuery = useJobs()
  const foldersQuery = useFolders()
  const [search, setSearch] = useState('')
  const [includeSubfolders, setIncludeSubfolders] = useState(false)
  const [params, setParams] = useSearchParams()
  const folderParam = params.get('folder') ?? ''
  const view: ViewMode = params.get('view') === 'tiles' ? 'tiles' : 'table'
  // Every address this page links to keeps the chosen view.
  const withView = (address: string) => (view === 'tiles' ? `${address}${address.includes('?') ? '&' : '?'}view=tiles` : address)
  const openFolder = (folder: Folder | undefined) => navigate(withView(folder === undefined ? '/jobs' : folderAddress(folder)))
  const chooseView = (next: string) =>
    setParams((current) => {
      const updated = new URLSearchParams(current)
      if (next === 'tiles') updated.set('view', 'tiles')
      else updated.delete('view')
      return updated
    })
  const [addingJob, setAddingJob] = useState(false)
  // The folders of the table start closed; these are the ones a click opened.
  const [openGroups, setOpenGroups] = useState<ReadonlySet<string>>(new Set())
  const toggleGroup = (path: string) =>
    setOpenGroups((current) => {
      const next = new Set(current)
      if (!next.delete(path)) next.add(path)
      return next
    })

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
    const openedPath = opened?.path.join('/')
    for (const path of paths) {
      const inPath = shown.filter((job) => (job.folder_id === 0 ? '' : job.folder) === path)
      // A search opens every folder that holds a match, and the open folder's own jobs are never hidden.
      const open = query !== '' || path === openedPath || openGroups.has(path)
      rows.push({ kind: 'group', path, count: inPath.length, open })
      if (open) rows.push(...inPath.map((job): Row => ({ kind: 'job', job })))
    }
  } else {
    rows.push(...shown.map((job): Row => ({ kind: 'job', job })))
  }
  // The same groups as cards: one section per folder path, in the table's order.
  const openedPathText = opened?.path.join('/')
  const cardSections = grouped
    ? rows.flatMap((row) => (row.kind === 'group' ? [{ path: row.path, jobs: shown.filter((job) => (job.folder_id === 0 ? '' : job.folder) === row.path) }] : []))
    : shown.length > 0
      ? [{ path: openedPathText ?? '', jobs: shown }]
      : []
  const openIsEmpty = opened !== undefined && !allJobs.some((job) => inOpenFolder(job))

  const emptyMessage = openIsEmpty ? (
    <p className="jobs-no-match">No jobs in this folder yet</p>
  ) : (
    <div className="jobs-no-match">
      <p>No job matches your search</p>
      <p className="jobs-quiet">Clear the search or pick another folder to see more jobs.</p>
    </div>
  )

  const columns: DataColumn<Row>[] = [
    {
      key: 'job',
      header: 'Job',
      render: (row) => {
        if (row.kind === 'group') {
          const name = row.path === '' ? NO_FOLDER : jobFolderText(row.path)
          const count = plural(row.count, 'job', 'jobs')
          return (
            <button
              type="button"
              className="jobs-group"
              aria-expanded={row.open}
              aria-label={`Jobs in ${name}, ${count}`}
              onClick={() => toggleGroup(row.path)}
            >
              <Chevron open={row.open} />
              <Icon name="folder" />
              <span>{name}</span>
              <span className="jobs-count">{count}</span>
            </button>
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
        <Segmented
          className="jobs-view-switch"
          label="Show jobs as"
          options={[
            { value: 'table', label: 'Table' },
            { value: 'tiles', label: 'Tiles' },
          ]}
          value={view}
          onChange={chooseView}
        />
      </div>
      <h2 className="jobs-path">
        <Link to={withView('/jobs')}>Jobs</Link>
        {trail.map((step) => (
          <span key={step.id}>
            {' / '}
            <Link to={withView(folderAddress(step))}>{step.name}</Link>
          </span>
        ))}
      </h2>
      {folderParam !== '' && opened === undefined && (
        <Note tone="warning">{`There is no folder “${folderParam}”, so every job is shown.`}</Note>
      )}
      {view === 'tiles' ? (
        cardSections.length === 0 ? (
          <Card>{emptyMessage}</Card>
        ) : (
          <div className="jobs-sections">
            {cardSections.map((cardSection, index) => {
              const name = cardSection.path === '' ? NO_FOLDER : jobFolderText(cardSection.path)
              const target = cardSection.path === '' || cardSection.path === openedPathText ? undefined : findFolderByPath(folders, cardSection.path)
              // A folder path may hold spaces, which aria-labelledby would read as several ids.
              const headingId = `jobs-section-${index}`
              return (
                <section key={cardSection.path} className="jobs-section" aria-labelledby={headingId}>
                  <div className="jobs-section-head">
                    <Icon name="folder" />
                    <h2 id={headingId} className="jobs-section-name">
                      {name}
                    </h2>
                    <span className="jobs-count">{plural(cardSection.jobs.length, 'job', 'jobs')}</span>
                    {target && (
                      <Link className="jobs-section-open" to={withView(folderAddress(target))}>
                        Open folder
                      </Link>
                    )}
                  </div>
                  <div className="jobs-cards">
                    {cardSection.jobs.map((job) => (
                      <JobCard key={job.id} job={job} run={newestRunByJob.get(job.id)} runsQuery={runsQuery} />
                    ))}
                  </div>
                </section>
              )
            })}
          </div>
        )
      ) : (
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
            emptyMessage
          }
        />
      </Card>
      )}
    </div>
  )
}
