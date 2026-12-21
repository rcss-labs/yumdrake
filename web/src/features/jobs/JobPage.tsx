import { useState } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { errorMessage } from '../../api/client'
import { ApiError } from '../../api/error'
import type { JobDetail } from '../../api/types'
import { useCan } from '../../api/hooks'
import { canSomewhere } from '../../auth/permissions'
import { useMe } from '../../auth/session'
import { Button, Card, ConfirmDialog, ErrorState, Loading, Note, PageHeader, Tabs, type TabItem } from '../../ui'
import { useAssistant, useAssistantPage, useFeatureOn } from '../assistant/context'
import { S } from '../assistant/strings'
import { DefinitionTab } from './DefinitionTab'
import { EditJobSourceForm } from './EditJobSourceForm'
import { HistoryTab } from './HistoryTab'
import { JobFacts } from './JobFacts'
import { RunTab } from './RunTab'
import { TriggersTab } from './TriggersTab'
import { jobFolderText } from './folderPaths'
import { useDeleteJob, useJob } from './jobQueries'
import { requiresSentences } from './requiresText'
import './job-page.css'

const tabs: TabItem[] = [
  { id: 'history', label: 'History' },
  { id: 'run', label: 'Run' },
  { id: 'definition', label: 'Definition' },
]
const triggersTab: TabItem = { id: 'triggers', label: 'Triggers' }
const defaultTab = 'history'
const panelId = (tabId: string) => `job-panel-${tabId}`

function serviceCount(job: JobDetail): number {
  const names = new Set<string>()
  for (const group of job.definition?.groups ?? []) {
    for (const service of group.services ?? []) names.add(service)
  }
  return names.size
}

function approvalText(job: JobDetail): string {
  const labels = job.definition?.approval?.labels ?? []
  return labels.length > 0 ? `Needs approval in ${labels.join(', ')}` : 'No approval needed'
}

export function JobPage() {
  const { id = '' } = useParams()
  const [searchParams, setSearchParams] = useSearchParams()
  const canDo = useCan()
  const query = useJob(id)
  const navigate = useNavigate()
  const remove = useDeleteJob(id)
  const [editing, setEditing] = useState(false)
  const [confirmingDelete, setConfirmingDelete] = useState(false)
  const assistant = useAssistant()
  const me = useMe()
  const featureOn = useFeatureOn()
  const canAskAssistant = assistant.visible && featureOn('explain_job') && canSomewhere(me, 'use_assistant')
  useAssistantPage({ page: 'job', job_id: query.data?.id }, query.data?.title || undefined)

  if (query.isPending) return <Loading />
  const notFound = (
    <>
      <PageHeader title="Job not found" lead="There is no job at this address. It may have been removed." />
      <Card>
        <Link to="/jobs">Go to Jobs</Link>
      </Card>
    </>
  )
  if (query.isError) {
    if (query.error instanceof ApiError && query.error.status === 404) {
      return notFound
    }
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  }
  // The API still takes a row number in place of a job's id, for existing clients; a web address names the job only.
  if (query.data.job_id !== id) {
    return notFound
  }

  const job = query.data
  const definition = job.definition
  const jobTabs = (definition?.triggers?.length ?? 0) > 0 ? [...tabs, triggersTab] : tabs
  const requested = searchParams.get('tab')
  const active = jobTabs.some((tab) => tab.id === requested) ? (requested as string) : defaultTab
  const activeLabel = jobTabs.find((tab) => tab.id === active)?.label ?? ''
  const count = serviceCount(job)
  const requires = requiresSentences(definition?.requires)
  const jobId = job.job_id || definition?.id || ''
  const canManage = canDo('manage_jobs', { folderId: job.folder_id })
  const name = job.title || job.path
  const deleteJob = () => {
    setConfirmingDelete(false)
    remove.mutate(undefined, { onSuccess: () => navigate('/jobs') })
  }

  return (
    <>
      <PageHeader
        crumbs={
          <>
            <Link to="/jobs">Jobs</Link>
            <span aria-hidden="true">/</span>
            <span>{job.folder === '' ? 'No folder yet' : jobFolderText(job.folder)}</span>
          </>
        }
        title={job.title || job.path}
        lead={
          (jobId || definition) && (
            <span className="job-meta">
              {jobId && <span className="mono">{jobId}</span>}
              {definition && <span>{`Deploys ${count} ${count === 1 ? 'service' : 'services'}`}</span>}
              {definition && <span>{approvalText(job)}</span>}
            </span>
          )
        }
        actions={
          // The button only opens the Run tab, which says what the person may do there.
          <div className="job-run">
            <Button variant="primary" disabled={!job.runnable} onClick={() => setSearchParams({ tab: 'run' }, { replace: true })}>
              Run this job
            </Button>
            {!job.runnable && <span className="job-sub">This job has no definition that can be run yet</span>}
            {canAskAssistant && (
              <Button
                onClick={() => assistant.open({ task: 'explain_job', context: { page: 'job', job_id: job.id } })}
              >
                {S.explainJob}
              </Button>
            )}
            {canManage && (
              <>
                <Button onClick={() => setEditing(true)}>Edit source</Button>
                <Button variant="danger" loading={remove.isPending} onClick={() => setConfirmingDelete(true)}>
                  Delete job
                </Button>
              </>
            )}
          </div>
        }
      />
      {requires.length > 0 && (
        <div className="job-requires">
          {requires.map((sentence) => (
            <p key={sentence}>{sentence}</p>
          ))}
        </div>
      )}
      {remove.error && <Note tone="error">{errorMessage(remove.error)}</Note>}
      {canManage && editing && <EditJobSourceForm job={job} routeId={id} onDone={() => setEditing(false)} />}
      <ConfirmDialog
        open={confirmingDelete}
        title={`Delete ${name}?`}
        body="This removes the job with its schedules, its triggers and every run of it: logs, approvals and deployment history. It cannot be undone. The YAML file in GitHub is not touched."
        confirmLabel="Delete job"
        danger
        onConfirm={deleteJob}
        onCancel={() => setConfirmingDelete(false)}
      />
      <JobFacts job={job} />
      <Tabs
        label="Job sections"
        tabs={jobTabs}
        active={active}
        panelId={panelId}
        onChange={(tab) => setSearchParams({ tab }, { replace: true })}
      />
      <div role="tabpanel" id={panelId(active)} aria-label={activeLabel} className="job-panel">
        {active === 'history' && <HistoryTab job={job} />}
        {active === 'run' && <RunTab job={job} />}
        {active === 'triggers' && <TriggersTab job={job} />}
        {active === 'definition' && (
          <DefinitionTab job={job} routeId={id} canSync={canManage} />
        )}
      </div>
    </>
  )
}
