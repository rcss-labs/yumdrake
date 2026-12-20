// One run: where it stands, what can be done about it, its plan, its steps and its console.
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { Link, useParams } from 'react-router-dom'
import { useCan } from '../../api/hooks'
import type { Target } from '../../auth/permissions'
import { ApiError } from '../../api/error'
import type { RunDetail } from '../../api/types'
import { isFinalRunState } from '../../api/types'
import { Button, Card, ErrorState, Loading, Note, PageHeader, Time } from '../../ui'
import { FreezeBanner } from '../freezes/FreezeBanner'
import { useAssistant, useAssistantPage } from '../assistant/context'
import { EmergencyStart } from './EmergencyStart'
import { Console, type FocusLine } from './Console'
import { PlanPanel } from './PlanPanel'
import { Reconcile } from './Reconcile'
import { RunActions } from './RunActions'
import { RunFacts } from './RunFacts'
import { RunRefText } from './RunRefText'
import { RunStatusPill } from './RunStatusPill'
import { StepApprovalsPanel } from './StepApprovalsPanel'
import { defaultStep, RunProgress } from './RunProgress'
import { RunTimeline } from './RunTimeline'
import { WhatFailed } from './WhatFailed'
import { planningStep } from './consoleModel'
import { plural, serviceProgress, updatedCount, withWarnings } from './runModel'
import { useConsoleScope, type ConsoleScope } from './scope'
import { useRunLive } from './useRunLive'
import { jobAddress } from '../jobs/folderPaths'
import './run-page.css'

const upperFirst = (text: string) => text.charAt(0).toUpperCase() + text.slice(1)

// The reasons the engine writes when nothing more specific is known (internal/engine/advance.go defaultEndReason).
const defaultEndReasons = {
  cancelled: "cancelled at a person's request",
  invalidated: 'the targets changed since the plan was made, so nothing was run',
}

/** The server's reason, capitalised, when it says more than the state already does. */
function extraReason(reason: string, fixed: string): string {
  return reason && reason !== fixed ? upperFirst(reason) : ''
}

/** What the end reason says about the steps that ran after the run: which failed, and that the always steps did not run. */
function afterwardsNote(run: RunDetail): string {
  const reason = run.end_reason ?? ''
  return /afterwards|The always steps did not run/i.test(reason) ? `. ${reason}` : ''
}

function stateSentence(run: RunDetail): ReactNode {
  const total = serviceProgress(run).length
  const updated = updatedCount(run)
  switch (run.state) {
    case 'resolving':
      return 'Planning: reading current versions and config'
    case 'planned':
      return 'Review the plan, then start'
    case 'waiting_approval':
      return (
        <>
          Waiting for approval, expires <Time iso={run.approval?.expires_at} fallback="at an unknown time" />
        </>
      )
    case 'queued':
      return run.wait_reason ? <RunRefText text={run.wait_reason} /> : 'Waiting for its turn'
    case 'running':
      if (run.failure_steps_started_at && !run.always_steps_started_at) return run.wait_reason || 'Running the steps for a run that failed or partly failed'
      if (run.success_steps_started_at || run.always_steps_started_at) return run.wait_reason || 'Running the steps for a finished run'
      return `${updated} of ${plural(total, 'service')} updated so far`
    case 'cancelling':
      return 'Cancelling: waiting for services already rolling to finish'
    case 'needs_reconciliation': {
      const unconfirmed = run.summary.counts.unknown
      return `${plural(unconfirmed, 'outcome')} could not be confirmed. Its services stay locked until they are resolved`
    }
    case 'succeeded':
      return (
        <>
          {`All ${plural(total, 'service')} updated`}
          <RunRefText text={afterwardsNote(run)} />
        </>
      )
    case 'partially_succeeded':
      return (
        <>
          {`Failed, ${updated} of ${plural(total, 'service')} updated`}
          <RunRefText text={afterwardsNote(run)} />
          {run.restore_note ? `. ${run.restore_note}` : ''}
        </>
      )
    case 'failed':
      return (
        <>
          {`${updated} of ${plural(total, 'service')} updated`}
          <RunRefText text={afterwardsNote(run)} />
          {run.restore_note ? `. ${run.restore_note}` : ''}
        </>
      )
    case 'cancelled': {
      // The API does not send who cancelled yet; cancelled_by_name is read when it does.
      const who = run.cancelled_by_name
      const detail = extraReason(run.end_reason, defaultEndReasons.cancelled)
      return (
        <>
          {`Cancelled${who ? ` by ${who}` : ''}.`}
          {detail && (
            <>
              {' '}
              <RunRefText text={`${detail}.`} />
            </>
          )}
          {` ${plural(updated, 'service')} had already been updated`}
        </>
      )
    }
    case 'invalidated': {
      const detail = extraReason(run.end_reason, defaultEndReasons.invalidated)
      return (
        <>
          {'The targets changed after this plan was made'}
          {detail && (
            <>
              {'. '}
              <RunRefText text={detail} />
            </>
          )}
        </>
      )
    }
    case 'rejected':
      // The engine's reason already says who: "rejected by <name>".
      return (
        <>
          <RunRefText text={upperFirst(run.end_reason || 'rejected')} /> <Time iso={run.state_changed_at} />
        </>
      )
    case 'expired':
      return (
        <>
          Expired{run.end_reason ? ': ' : ''}
          {run.end_reason && <RunRefText text={run.end_reason} />} <Time iso={run.state_changed_at} />
        </>
      )
  }
}

const planningStates: RunDetail['state'][] = ['resolving', 'planned', 'waiting_approval', 'queued']

export function RunPage() {
  const { id = '' } = useParams()
  // Keyed by the run so moving to another run (after Restore or Run again) starts with a clean page.
  return <RunView key={id} id={Number(id)} />
}

function RunView({ id }: { id: number }) {
  const [addressScope, setScope, chosen] = useConsoleScope()
  const live = useRunWithLogAccess(id)
  const run = live.run
  // An address that names no scope opens By step on the step that matters most; Full log is ?view=log.
  const opening = !chosen && run ? defaultStep(run) : undefined
  const scope: ConsoleScope = opening ? { kind: 'step', step: opening } : addressScope
  // The run carries its job's name, not the numeric id the context asks for; the server finds the job from the run.
  useAssistantPage({ page: 'run', run_id: id, environment: run?.environment }, run?.job_name || undefined)
  const focusLine = useLogFocus(id, run, setScope)

  if (live.error && !run) {
    if (live.error instanceof ApiError && live.error.status === 404) {
      return (
        <>
          <PageHeader title="Run not found" lead="There is no run at this address." />
          <Card>
            <Link to="/runs">Go to all runs</Link>
          </Card>
        </>
      )
    }
    return <ErrorState error={live.error} onRetry={live.reload} />
  }
  if (!run) return <Loading />

  const failedStates: RunDetail['state'][] = ['partially_succeeded', 'failed']
  return (
    <div className="run-page">
      <PageHeader
        crumbs={
          <>
            <Link to="/jobs">Jobs</Link>
            <span aria-hidden="true">/</span>
            <Link to={jobAddress(run.job_id)}>{run.job_name || run.job_id}</Link>
            <span aria-hidden="true">/</span>
            <span>Run #{run.id}</span>
          </>
        }
        title={
          <>
            Run #{run.id} <RunStatusPill run={run} />
          </>
        }
        lead={<span data-testid="run-lead">{stateSentence(run)}</span>}
      />
      {live.error && !isFinalRunState(run.state) && (
        <Note tone="warning" data-testid="live-stopped">
          Live updates stopped: {live.error.message}. The state shown is the last known state, and it may be out of date.{' '}
          <Button size="sm" onClick={live.retry}>
            Retry
          </Button>
        </Note>
      )}
      {run.webhook_failure && (
        <Note tone="warning" data-testid="webhook-failure">
          Webhook not delivered: {run.webhook_failure}
        </Note>
      )}
      <RunActions run={run} reload={live.reload} />
      <EmergencyStart run={run} reload={live.reload} />
      <StepApprovalsPanel runId={run.id} runFinal={isFinalRunState(run.state)} />
      <RunFacts run={run} />
      {planningStates.includes(run.state) && <FreezeBanner environment={run.environment} job={run.job_id} />}
      {run.state === 'needs_reconciliation' && <Reconcile run={run} onShowLog={setScope} />}
      {(failedStates.includes(run.state) || run.state === 'cancelled' || withWarnings(run)) && <WhatFailed run={run} onShowLog={setScope} />}
      <PlanPanel run={run} />
      <RunProgress run={run} scope={scope} onSelect={setScope} />
      <RunTimeline run={run} />
      <Console run={run} live={live} scope={scope} focusLine={focusLine} />
    </div>
  )
}

// Log access depends on the run's label, environment and folder, which are known once the run has loaded; until
// then the person's general right decides (a person whose logs are scoped gets them once the run is known).
function useRunWithLogAccess(id: number) {
  const can = useCan()
  const [target, setTarget] = useState<Target>({})
  const live = useRunLive(id, { logs: can('view_logs', target) })
  const run = live.run
  if (run && (target.label !== run.label || target.environment !== run.environment || target.folderId !== run.folder_id)) {
    setTarget({ label: run.label, environment: run.environment, folderId: run.folder_id })
  }
  return live
}

/**
 * The log line the assistant pointed at, when it is one of this run: the console is moved to the leg of
 * the line once per citation, so the person can still choose another scope afterwards.
 */
function useLogFocus(id: number, run: RunDetail | undefined, setScope: (scope: ConsoleScope) => void): FocusLine | undefined {
  const { focus } = useAssistant()
  const citation = focus && focus.kind === 'log' && focus.run_id === id && focus.leg_id !== undefined && focus.seq !== undefined ? focus : null
  const legId = citation?.leg_id
  const seq = citation?.seq
  const leg = run && legId !== undefined ? run.legs.find((candidate) => candidate.id === legId) : undefined
  const appliedFor = useRef<FocusLine | undefined>(undefined)
  useEffect(() => {
    if (legId === undefined || seq === undefined) {
      appliedFor.current = undefined
      return
    }
    if (!leg || (appliedFor.current?.legId === legId && appliedFor.current.seq === seq)) return
    appliedFor.current = { legId, seq }
    if (leg.kind === 'step') setScope({ kind: 'leg', step: leg.step, service: leg.service })
    else setScope({ kind: 'step', step: planningStep(leg.kind) })
  }, [legId, seq, leg, setScope])
  return legId !== undefined && seq !== undefined ? { legId, seq } : undefined
}
