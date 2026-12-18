// The approvals a run is waiting on, shown on the run page, and the Approve / Reject controls every waiting approval shares.
import { useId, useState } from 'react'
import { errorMessage } from '../../api/client'
import type { StepApproval } from '../../api/types'
import { Button, Card, ConfirmDialog, Field, Note, Time } from '../../ui'
import { stepApprovalsRefreshMs, useDecideStepApproval, useRunStepApprovals } from '../approvals/stepApprovals'
import './step-approvals.css'

const stateLabels: Record<Exclude<StepApproval['state'], 'open'>, string> = {
  approved: 'Approved',
  rejected: 'Rejected',
  expired: 'Expired',
  cancelled: 'Cancelled',
}

/** Only web links open from a card: http, https or a path on this site. Anything else (javascript:, data:) is not shown. */
function safeLink(link: string): string | undefined {
  const trimmed = link.trim()
  if (/^https?:\/\//i.test(trimmed) || (trimmed.startsWith('/') && !trimmed.startsWith('//'))) return trimmed
  return undefined
}

/** "Needs 2 approvals" when more than one is needed, otherwise nothing. */
export function neededText(required: number): string {
  return required > 1 ? `Needs ${required} approvals` : ''
}

/** Open requests first, each group newest first. */
function inDisplayOrder(approvals: StepApproval[]): StepApproval[] {
  const newestFirst = [...approvals].sort((a, b) => Date.parse(b.requested_at) - Date.parse(a.requested_at))
  return [...newestFirst.filter((approval) => approval.state === 'open'), ...newestFirst.filter((approval) => approval.state !== 'open')]
}

export interface StepApprovalsPanelProps {
  runId: number
  /** True once the run has finished; a run that is not final refreshes its approvals every 15 seconds. */
  runFinal?: boolean
}

/** The run's step approvals, newest open first. Renders nothing when the run has none. */
export function StepApprovalsPanel({ runId, runFinal = false }: StepApprovalsPanelProps) {
  const headingId = useId()
  const query = useRunStepApprovals(runId, { refetchInterval: runFinal ? undefined : stepApprovalsRefreshMs })
  const approvals = query.data?.step_approvals ?? []
  if (approvals.length === 0) return null
  return (
    <section className="step-approvals" aria-labelledby={headingId}>
      <h2 id={headingId} className="step-approvals-heading">
        Step approvals
      </h2>
      {inDisplayOrder(approvals).map((approval) => (
        <StepApprovalCard key={approval.id} approval={approval} />
      ))}
    </section>
  )
}

function StepApprovalCard({ approval }: { approval: StepApproval }) {
  const titleId = useId()
  const link = approval.link ? safeLink(approval.link) : undefined
  const who = [approval.groups.length > 0 && `Groups: ${approval.groups.join(', ')}`, approval.users.length > 0 && `People: ${approval.users.join(', ')}`]
    .filter(Boolean)
    .join(' · ')
  const approvedSoFar = approval.votes.filter((vote) => vote.decision === 'approved').length
  const decidedBy = approval.decided_by.map((person) => person.name || person.email).join(', ')

  return (
    <Card className="step-approval-card" role="article" aria-labelledby={titleId}>
      <h3 id={titleId} className="step-approval-title">
        {approval.title}
      </h3>
      <p className="step-approval-meta">
        Step <span className="mono">{approval.step}</span> in <span>{approval.job}</span>, <span>{approval.environment}</span>
      </p>
      {approval.state === 'open' ? (
        <p className="step-approval-state">Waiting for approval</p>
      ) : (
        <p className="step-approval-state">
          {stateLabels[approval.state]}
          {decidedBy && ` by ${decidedBy}`}
          {approval.decided_at && (
            <>
              {' '}
              <Time iso={approval.decided_at} />
            </>
          )}
        </p>
      )}
      {approval.summary && <p className="step-approval-summary">{approval.summary}</p>}
      {link && (
        <a className="step-approval-link" href={link} target="_blank" rel="noopener noreferrer">
          Details
        </a>
      )}
      {who && <p className="step-approval-meta">{who}</p>}
      {approval.required > 1 && (
        <>
          <p className="step-approval-meta">{neededText(approval.required)}</p>
          <p className="step-approval-meta">{`${approvedSoFar} of ${approval.required} so far`}</p>
        </>
      )}
      {approval.votes.length > 0 && (
        <ul className="step-approval-votes" aria-label="Votes">
          {approval.votes.map((vote) => (
            <li key={`${vote.person.user_id}-${vote.at}`}>
              <span>{vote.person.name || vote.person.email}</span> {vote.decision}
              {vote.comment && <span>: {vote.comment}</span>} <Time iso={vote.at} />
            </li>
          ))}
        </ul>
      )}
      <p className="step-approval-meta">
        Requested by {approval.requested_by} <Time iso={approval.requested_at} />
      </p>
      {approval.expires_at && (
        <p className="step-approval-meta">
          Expires <Time iso={approval.expires_at} />
        </p>
      )}
      <StepApprovalDecision approval={approval} />
    </Card>
  )
}

/**
 * The comment and the Approve and Reject buttons for an open approval this person may decide. For an open
 * approval they may not decide it shows why; anything else shows nothing. Reject asks first.
 */
export function StepApprovalDecision({ approval }: { approval: StepApproval }) {
  const decide = useDecideStepApproval()
  const [comment, setComment] = useState('')
  const [confirmingReject, setConfirmingReject] = useState(false)
  const [failure, setFailure] = useState('')

  if (approval.state !== 'open') return null
  if (!approval.may_decide) {
    return approval.reason ? <p className="step-approval-reason">{approval.reason}</p> : null
  }

  async function send(decision: 'approve' | 'reject') {
    setFailure('')
    try {
      await decide.mutateAsync({ id: approval.id, runId: approval.run_id, decision, comment })
      setComment('')
    } catch (error) {
      setFailure(errorMessage(error))
    }
  }

  return (
    <div className="step-approval-decision">
      <Field label="Comment (optional)">
        <textarea className="step-approval-comment" rows={2} value={comment} onChange={(event) => setComment(event.target.value)} />
      </Field>
      <div className="step-approval-actions">
        <Button variant="primary" loading={decide.isPending} onClick={() => void send('approve')}>
          Approve
        </Button>
        <Button variant="danger" disabled={decide.isPending} onClick={() => setConfirmingReject(true)}>
          Reject
        </Button>
      </div>
      {failure && <Note tone="error">{failure}</Note>}
      <ConfirmDialog
        open={confirmingReject}
        title="Reject this step?"
        body="Rejecting fails the step that asked, and the run fails with it (its on_failure steps still run). This cannot be undone."
        confirmLabel="Reject step"
        danger
        onConfirm={() => {
          setConfirmingReject(false)
          void send('reject')
        }}
        onCancel={() => setConfirmingReject(false)}
      />
    </div>
  )
}
