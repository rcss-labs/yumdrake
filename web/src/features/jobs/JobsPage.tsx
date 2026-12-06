import { Fragment, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import type { Folder, JobSummary, RunSummary } from '../../api/types'
import { canSomewhere } from '../../auth/permissions'
import { useMe } from '../../auth/session'
import { Button, Card, DataTable, EmptyState, ErrorState, Icon, Loading, Note, PageHeader, SearchBox, Segmented, Tag, Time } from '../../ui'
import type { DataColumn } from '../../ui'
import { RunStatusPill } from '../runs/RunStatusPill'
import { AddJobForm } from './AddJobForm'
import { findFolderByPath, folderAddress, jobAddress, trailTo } from './folderPaths'
import { useRuns } from '../runs/queries'
import { useFolders, useJobs } from './queries'
import './jobs.css'

/** A folder row (id 0 stands for jobs whose first good sync has not set a folder yet) or a job row, each at a depth of the tree. */
type Row = { kind: 'group'; id: number; name: string; count: number; open: boolean; depth: number } | { kind: 'job'; job: JobSummary; depth: number }

const NO_FOLDER = 'No folder yet'
const NO_FOLDER_ID = 0
const INDENT_PX = 24
const VIEW_STORAGE_KEY = 'yumdrake.jobs.view'

const byName = (a: Folder, b: Folder) => a.name.localeCompare(b.name)

/** The view saved by the last choice; storage can be unavailable or throw, and then nothing is saved. */
function savedView(): ViewMode | null {
  try {
    const value = window.localStorage.getItem(VIEW_STORAGE_KEY)
    return value === 'tiles' || value === 'table' ? value : null
  } catch {
    return null
  }
}

function saveView(view: ViewMode) {
  try {
    window.localStorage.setItem(VIEW_STORAGE_KEY, view)
  } catch {
    // Not remembered; the address still holds the choice.
  }
}

/** One section of the tiles view: a folder's own jobs under the names of its path below the open folder. */
type CardSection = { key: string; parts: string[]; folder: Folder | undefined; jobs: JobSummary[] }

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
  const [params, setParams] = useSearchParams()
  const folderParam = params.get('folder') ?? ''
  // An explicit view in the address wins, then the last choice saved on this browser, then the table.
  const viewParam = params.get('view')
  const explicitView: ViewMode | null = viewParam === 'tiles' || viewParam === 'table' ? viewParam : null
  const view: ViewMode = explicitView ?? savedView() ?? 'table'
  // Every address this page links to keeps an explicitly chosen view.
  const withView = (address: string) => (explicitView ? `${address}${address.includes('?') ? '&' : '?'}view=${explicitView}` : address)
  const openFolder = (folder: Folder | undefined) => navigate(withView(folder === undefined ? '/jobs' : folderAddress(folder)))
  const chooseView = (next: string) => {
    const chosen: ViewMode = next === 'tiles' ? 'tiles' : 'table'
    saveView(chosen)
    setParams((current) => {
      const updated = new URLSearchParams(current)
      updated.set('view', chosen)
      return updated
    })
  }
  const [addingJob, setAddingJob] = useState(false)
  // The folders of the table start closed; these are the ids of the ones a click opened.
  const [openGroups, setOpenGroups] = useState<ReadonlySet<number>>(new Set())
  const toggleGroup = (id: number) =>
    setOpenGroups((current) => {
      const next = new Set(current)
      if (!next.delete(id)) next.add(id)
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
  const scopeId = opened?.id ?? null
  const matches = (job: JobSummary) => query === '' || `${job.job_id} ${job.title} ${job.folder} ${job.path}`.toLowerCase().includes(query)
  const matching = allJobs.filter(matches)
  const ownJobs = (folderId: number) => matching.filter((job) => job.folder_id === folderId)
  const childFolders = (parentId: number | null) => folders.filter((folder) => folder.parent_id === parentId).sort(byName)
  // How many jobs a folder row counts: all below it, or only the matches while searching.
  const countIn = (folder: Folder): number =>
    query === '' ? folder.job_count_total : ownJobs(folder.id).length + childFolders(folder.id).reduce((sum, child) => sum + countIn(child), 0)

  // The tree of the open folder (or the top): its subfolders sorted by name, each opening into its own subfolders and jobs, then its own jobs.
  const rows: Row[] = []
  const addFolder = (folder: Folder, depth: number) => {
    const count = countIn(folder)
    if (count === 0) return
    // A search opens every folder that holds a match.
    const open = query !== '' || openGroups.has(folder.id)
    rows.push({ kind: 'group', id: folder.id, name: folder.name, count, open, depth })
    if (!open) return
    for (const child of childFolders(folder.id)) addFolder(child, depth + 1)
    rows.push(...ownJobs(folder.id).map((job): Row => ({ kind: 'job', job, depth: depth + 1 })))
  }
  for (const child of childFolders(scopeId)) addFolder(child, 0)
  if (opened) {
    rows.push(...ownJobs(opened.id).map((job): Row => ({ kind: 'job', job, depth: 0 })))
  } else {
    const loose = ownJobs(NO_FOLDER_ID)
    if (loose.length > 0) {
      const open = query !== '' || openGroups.has(NO_FOLDER_ID)
      rows.push({ kind: 'group', id: NO_FOLDER_ID, name: NO_FOLDER, count: loose.length, open, depth: 0 })
      if (open) rows.push(...loose.map((job): Row => ({ kind: 'job', job, depth: 1 })))
    }
  }

  // The same jobs as cards: the open folder's own jobs, then each folder below it that has jobs, in tree order.
  const cardSections: CardSection[] = []
  const scopeDepth = opened?.path.length ?? 0
  if (opened) {
    const own = ownJobs(opened.id)
    if (own.length > 0) cardSections.push({ key: `folder-${opened.id}`, parts: [opened.name], folder: undefined, jobs: own })
  }
  const addCardSections = (folder: Folder) => {
    const own = ownJobs(folder.id)
    if (own.length > 0) cardSections.push({ key: `folder-${folder.id}`, parts: folder.path.slice(scopeDepth), folder, jobs: own })
    for (const child of childFolders(folder.id)) addCardSections(child)
  }
  for (const child of childFolders(scopeId)) addCardSections(child)
  if (!opened) {
    const loose = ownJobs(NO_FOLDER_ID)
    if (loose.length > 0) cardSections.push({ key: 'no-folder', parts: [NO_FOLDER], folder: undefined, jobs: loose })
  }
  const openIsEmpty = opened !== undefined && opened.job_count_total === 0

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
          const name = row.name
          const count = plural(row.count, 'job', 'jobs')
          return (
            <button
              type="button"
              className="jobs-group"
              aria-expanded={row.open}
              aria-label={`Jobs in ${name}, ${count}`}
              style={{ paddingLeft: row.depth * INDENT_PX }}
              onClick={() => toggleGroup(row.id)}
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
          <div style={{ paddingLeft: row.depth * INDENT_PX }}>
            {job.job_id === '' ? (
              // A file registered before jobs had to name themselves: it has no address, so no page.
              <span>{job.title || job.path}</span>
            ) : (
              <Link to={jobAddress(job.job_id)}>{job.title || job.path}</Link>
            )}{' '}
            <ProblemIcon job={job} />
            <div className="mono jobs-quiet">{job.job_id || `${job.repo} on ${job.branch}`}</div>
          </div>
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
              // A folder name may hold spaces, which aria-labelledby would read as several ids.
              const headingId = `jobs-section-${index}`
              const ancestors = cardSection.parts.slice(0, -1)
              const last = cardSection.parts[cardSection.parts.length - 1]
              return (
                <section key={cardSection.key} className="jobs-section" aria-labelledby={headingId}>
                  <div className="jobs-section-head">
                    <Icon name="folder" />
                    <h2 id={headingId} className="jobs-section-name">
                      {ancestors.map((part, step) => (
                        <Fragment key={step}>
                          <span className="jobs-section-ancestor">{part} /</span>{' '}
                        </Fragment>
                      ))}
                      <span>{last}</span>
                    </h2>
                    <span className="jobs-count">{plural(cardSection.jobs.length, 'job', 'jobs')}</span>
                    {cardSection.folder && (
                      <Link className="jobs-section-open" to={withView(folderAddress(cardSection.folder))}>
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
          rowKey={(row) => (row.kind === 'job' ? `job-${row.job.id}` : `group-${row.id}`)}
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
