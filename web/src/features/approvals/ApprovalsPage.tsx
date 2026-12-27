import { useQueryClient } from '@tanstack/react-query'
import { useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { errorMessage } from '../../api/client'
import type { ApprovalItem } from '../../api/types'
import { useAssistantPage } from '../assistant/context'
import { Button, Card, ConfirmDialog, ErrorState, FilterBar, Loading, Note, PageHeader, Tag, Time, useListView, usualOrder, usualSort, type ListField } from '../../ui'
import { approvalsKey, useApprovals } from '../runs/queries'
import { useRejectRun } from './approvalsActions'
import { safeLink, stepApprovalsRefreshMs, useOpenStepApprovals } from './stepApprovals'
import { StepApprovalDecision, neededText } from '../runs/StepApprovalsPanel'
import type { StepApproval } from '../../api/types'
import './approvals.css'

function ApprovalCard({ item, onReject }: { item: ApprovalItem; onReject: (item: ApprovalItem) => void }) {
  const titleId = `approval-${item.run_id}`
  const versions = (item.versions ?? []).map((service) => `${service.service} ${service.version}`).join(', ')
  return (
    <Card className="approvals-card" role="article" aria-labelledby={titleId}>
      <div className="approvals-text">
        <div id={titleId} className="approvals-title">
          {item.requested_by_name} wants to run {item.job_name || item.job_id} in <span className="mono">{item.environment}</span>
          {item.label && (
            <>
              {' '}
              <Tag>{item.label}</Tag>
            </>
          )}
        </div>
        <div className="approvals-sub">
          {versions ? `${versions}. ` : ''}Requested <Time iso={item.requested_at} />. Expires <Time iso={item.expires_at} />.
        </div>
        {(item.inputs ?? []).length > 0 && (
          <div className="approvals-sub">
            Inputs: {(item.inputs ?? []).map((input) => `${input.title}: ${input.value === '' ? 'empty' : input.value}`).join('; ')}.
          </div>
        )}
        {(item.foreign_reasons ?? []).map((why) => (
          <div className="approvals-sub" key={why}>
            This run {why}.
          </div>
        ))}
        <div className="approvals-sub">{item.can_approve ? 'You can approve this run.' : item.reason}</div>
      </div>
      <div className="approvals-actions">
        <Link className="ui-btn ui-btn-default" to={`/runs/${item.run_id}`}>
          Details
        </Link>
        {item.can_approve && (
          <>
            {/* Approving needs the plan on screen, so this goes to the run page rather than approving here. */}
            <Link className="ui-btn ui-btn-primary" to={`/runs/${item.run_id}`}>
              Review and approve
            </Link>
            <Button variant="danger" onClick={() => onReject(item)}>
              Reject
            </Button>
          </>
        )}
      </div>
    </Card>
  )
}

function StepApprovalRow({ approval }: { approval: StepApproval }) {
  const titleId = `step-approval-${approval.id}`
  const link = approval.link ? safeLink(approval.link) : undefined
  return (
    <Card className="approvals-card" role="article" aria-labelledby={titleId}>
      <div className="approvals-text">
        <div id={titleId} className="approvals-title">
          {approval.title}
        </div>
        <div className="approvals-sub">
          <span>{approval.job}</span> · <span>{approval.environment}</span> · Step <span className="mono">{approval.step}</span>
        </div>
        {approval.summary && <div className="approvals-sub step-approval-summary">{approval.summary}</div>}
        {neededText(approval.required) && <div className="approvals-sub">{neededText(approval.required)}</div>}
        <div className="approvals-sub">
          Expires <Time iso={approval.expires_at} />
        </div>
        <StepApprovalDecision approval={approval} />
      </div>
      <div className="approvals-actions">
        {link && (
          <a className="ui-btn ui-btn-default" href={link} target="_blank" rel="noopener noreferrer">
            Details
          </a>
        )}
        <Link className="ui-btn ui-btn-default" to={`/runs/${approval.run_id}`}>
          Run #{approval.run_id}
        </Link>
      </div>
    </Card>
  )
}

/** A run waiting for approval and a step waiting in a run, in one shape so that one bar filters both groups. */
interface ApprovalRow {
  id: string
  job: string
  environment: string
  label: string
  by: string
  canDecide: 'yes' | 'no'
  since: string
  expires: string
  item?: ApprovalItem
  step?: StepApproval
}

const approvalFields: ListField<ApprovalRow>[] = [
  {
    key: 'job',
    label: 'Job',
    values: (row) => row.job,
    sort: (row) => row.job,
  },
  {
    key: 'environment',
    label: 'Environment',
    values: (row) => row.environment,
    sort: (row) => row.environment,
  },
  {
    key: 'label',
    label: 'Label',
    values: (row) => row.label,
    empty: 'No label',
    sort: (row) => row.label,
  },
  {
    key: 'by',
    label: 'Asked by',
    values: (row) => row.by,
    sort: (row) => row.by,
  },
  {
    key: 'can',
    label: 'Can I approve',
    values: (row) => row.canDecide,
    valueLabel: (value) => (value === 'yes' ? 'Yes' : 'No'),
  },
  {
    key: 'since',
    label: 'Waiting since',
    kind: 'time',
    time: (row) => row.since,
    sort: (row) => row.since || null,
  },
  {
    key: 'expires',
    label: 'Expires',
    kind: 'due',
    sort: (row) => row.expires || null,
  },
]

export function ApprovalsPage() {
  useAssistantPage({ page: 'approval' })
  const approvals = useApprovals()
  const stepApprovals = useOpenStepApprovals({
    refetchInterval: stepApprovalsRefreshMs,
  })
  const reject = useRejectRun()
  const queryClient = useQueryClient()
  const [rejecting, setRejecting] = useState<ApprovalItem | null>(null)
  const [failure, setFailure] = useState('')
  const rows = useMemo(
    (): ApprovalRow[] => [
      ...(approvals.data?.approvals ?? []).map((item): ApprovalRow => ({
        id: `run-${item.run_id}`,
        job: item.job_name || item.job_id,
        environment: item.environment,
        label: item.label ?? '',
        by: item.requested_by_name,
        canDecide: item.can_approve ? 'yes' : 'no',
        since: item.requested_at,
        expires: item.expires_at,
        item,
      })),
      ...(stepApprovals.data?.step_approvals ?? []).map((step): ApprovalRow => ({
        id: `step-${step.id}`,
        job: step.job,
        environment: step.environment,
        label: '',
        by: step.requested_by,
        canDecide: step.may_decide ? 'yes' : 'no',
        since: step.requested_at,
        expires: step.expires_at,
        step,
      })),
    ],
    [approvals.data, stepApprovals.data],
  )
  const list = useListView({
    fields: [usualOrder(rows), ...approvalFields],
    defaultSort: usualSort,
    text: (row) => `${row.item?.job_id ?? ''} ${row.step?.title ?? ''} ${row.item?.run_id ?? row.step?.run_id ?? ''}`,
  })
  const shown = list.apply(rows)
  const shownRuns = shown.filter((row) => row.item)
  const shownSteps = shown.filter((row) => row.step)
  const waiting = stepApprovals.data?.step_approvals ?? []

  async function confirmReject() {
    const item = rejecting
    if (!item) return
    setRejecting(null)
    setFailure('')
    try {
      await reject.mutateAsync({ runId: item.run_id })
    } catch (error) {
      setFailure(errorMessage(error))
      // The run may have been decided meanwhile: show the current list, not the stale card.
      await queryClient.invalidateQueries({ queryKey: approvalsKey })
    } finally {
      reject.reset()
    }
  }

  return (
    <>
      <PageHeader title="Approvals" lead="Runs waiting for a second person. Only jobs that ask for approval appear here." />
      {failure && <Note tone="error">{failure}</Note>}
      {approvals.isPending && <Loading />}
      {approvals.error && <ErrorState error={approvals.error} onRetry={() => void approvals.refetch()} />}
      {(rows.length > 0 || list.filtered) && <FilterBar list={list} rows={rows} shown={shown.length} noun={['approval', 'approvals']} searchLabel="Search approvals" />}
      {shownRuns.map((row) => (
        <ApprovalCard key={row.id} item={row.item!} onReject={setRejecting} />
      ))}
      {stepApprovals.error && <ErrorState error={stepApprovals.error} onRetry={() => void stepApprovals.refetch()} />}
      {shownSteps.length > 0 && (
        <section className="approvals-waiting" aria-labelledby="approvals-waiting-heading">
          <h2 id="approvals-waiting-heading">Waiting in a run</h2>
          {shownSteps.map((row) => (
            <StepApprovalRow key={row.id} approval={row.step!} />
          ))}
        </section>
      )}
      {list.filtered && rows.length > 0 && shown.length === 0 && <Card className="approvals-empty">No approval matches the filters</Card>}
      {approvals.data && approvals.data.approvals.length === 0 && stepApprovals.data && waiting.length === 0 && (
        <Card className="approvals-empty">Nothing is waiting for approval</Card>
      )}
      <ConfirmDialog
        open={rejecting !== null}
        title={`Reject run #${rejecting?.run_id ?? ''}?`}
        body="The run will be rejected and will not start. Nothing has been deployed."
        confirmLabel="Reject run"
        danger
        onConfirm={() => void confirmReject()}
        onCancel={() => setRejecting(null)}
      />
    </>
  )
}
