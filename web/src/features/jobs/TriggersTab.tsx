import { useState } from 'react'
import { Link } from 'react-router-dom'
import { errorMessage } from '../../api/client'
import type { JobDetail, Trigger, TriggerFiring } from '../../api/types'
import { Button, Card, ErrorState, Loading, Note, StatusPill, Tag, Time } from '../../ui'
import { useTrigger, useTriggerAction, useTriggers, type TriggerAction } from './triggerQueries'

const kindText = (trigger: Trigger) =>
  trigger.on === 'new-version'
    ? `A new version for ${trigger.group}${trigger.match ? ` matching ${trigger.match}` : ''}`
    : `A signed webhook request, signed with the secret ${trigger.secret}`

function stateText(trigger: Trigger): string {
  if (trigger.state === 'active') return 'On'
  if (trigger.state === 'paused') return trigger.pause_reason ? `Paused (${trigger.pause_reason})` : 'Paused'
  return 'Off'
}

function firingText(firing: TriggerFiring): string {
  const what = firing.detail ? ` ${firing.detail}` : ''
  if (firing.outcome === 'created') return `Started a run${what}`
  return `${firing.outcome === 'refused' ? 'Refused' : 'Skipped'}${what}: ${firing.reason}`
}

function Firings({ job, trigger }: { job: string; trigger: Trigger }) {
  const detail = useTrigger(job, trigger.name, trigger.id !== null)
  if (detail.isPending) return <Loading />
  if (detail.isError) return <ErrorState error={detail.error} onRetry={() => detail.refetch()} />
  if (detail.data.firings.length === 0) return <p>It has not fired yet.</p>
  return (
    <ul aria-label={`Firings of ${trigger.name}`}>
      {detail.data.firings.map((firing, index) => (
        <li key={`${firing.fired_at}-${index}`}>
          <Time iso={firing.fired_at} /> {firingText(firing)}
          {firing.run_id !== null && (
            <>
              {' '}
              <Link to={`/runs/${firing.run_id}`}>Run #{firing.run_id}</Link>
            </>
          )}
        </li>
      ))}
    </ul>
  )
}

function TriggerCard({ job, trigger }: { job: string; trigger: Trigger }) {
  const [showFirings, setShowFirings] = useState(false)
  const actions: Record<TriggerAction, ReturnType<typeof useTriggerAction>> = {
    enable: useTriggerAction(job, 'enable'),
    disable: useTriggerAction(job, 'disable'),
    pause: useTriggerAction(job, 'pause'),
    resume: useTriggerAction(job, 'resume'),
  }
  const failed = Object.values(actions).find((action) => action.isError)
  const status = trigger.state === 'active' ? 'succeeded' : trigger.state === 'paused' ? 'planned' : 'cancelled'
  return (
    <Card aria-label={trigger.name}>
      <h3>
        {trigger.name} <StatusPill status={status} label={stateText(trigger)} /> <Tag>{trigger.environment}</Tag>
      </h3>
      <p>{kindText(trigger)}</p>
      {trigger.state === 'off' && trigger.off_reason !== '' && <Note>{trigger.off_reason}</Note>}
      {trigger.state === 'off' && trigger.off_reason === '' && <p>Nothing starts a run until someone switches it on.</p>}
      {trigger.owner_name !== '' && trigger.state !== 'off' && <p>Owner: {trigger.owner_name}. Its runs are started as them.</p>}
      {trigger.allow_approval && <p>Its runs may wait for approval.</p>}
      {trigger.fire_url !== '' && (
        <p>
          Requests go to <code>POST {trigger.fire_url}</code>
        </p>
      )}
      {trigger.poll_error !== '' && <Note>The versions could not be looked at: {trigger.poll_error}</Note>}
      {trigger.pending_version !== '' && <p>Waiting for the previous run to finish: {trigger.pending_version}.</p>}
      {trigger.last_firing && (
        <p>
          Last result: {firingText(trigger.last_firing)} <Time iso={trigger.last_firing.fired_at} />
        </p>
      )}
      {failed?.error && <Note role="alert">{errorMessage(failed.error)}</Note>}
      <div>
        {trigger.state === 'off' && (
          <Button
            variant="primary"
            disabled={!trigger.can_enable || actions.enable.isPending}
            title={trigger.can_enable ? undefined : 'You may not run this job in this environment'}
            onClick={() => actions.enable.mutate(trigger)}
          >
            Switch on
          </Button>
        )}
        {trigger.state === 'active' && trigger.can_manage && <Button onClick={() => actions.pause.mutate(trigger)}>Pause</Button>}
        {trigger.state === 'paused' && trigger.can_manage && <Button onClick={() => actions.resume.mutate(trigger)}>Resume</Button>}
        {trigger.state !== 'off' && trigger.can_manage && <Button onClick={() => actions.disable.mutate(trigger)}>Switch off</Button>}
        {trigger.state !== 'off' && trigger.can_enable && (
          <Button onClick={() => actions.enable.mutate(trigger)} title="Switch it on again as yourself and become its owner">
            Take over
          </Button>
        )}
        {trigger.id !== null && (
          <Button onClick={() => setShowFirings((shown) => !shown)} aria-expanded={showFirings}>
            {showFirings ? 'Hide firings' : 'Last 20 firings'}
          </Button>
        )}
      </div>
      {showFirings && <Firings job={job} trigger={trigger} />}
    </Card>
  )
}

/** The triggers of a job: switch each on (you become its owner), pause, switch off, and read what it did. */
export function TriggersTab({ job }: { job: JobDetail }) {
  const triggers = useTriggers(job.job_id)
  if (triggers.isPending) return <Loading />
  if (triggers.isError) return <ErrorState error={triggers.error} onRetry={() => triggers.refetch()} />
  if (triggers.data.triggers.length === 0) return <p>This job declares no triggers.</p>
  return (
    <>
      <Note>A trigger in the job's file does nothing until a person who may run the job there switches it on. Changing it in the file switches it off again.</Note>
      {triggers.data.triggers.map((trigger) => (
        <TriggerCard key={trigger.name} job={job.job_id} trigger={trigger} />
      ))}
    </>
  )
}
