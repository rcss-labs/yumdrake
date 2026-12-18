import { useState } from 'react'
import type { RunDetail, RunLeg } from '../../api/types'
import { useCan } from '../../api/hooks'
import { useMe } from '../../auth/session'
import { Button, ConfirmDialog, DataTable, Note } from '../../ui'
import type { DataColumn } from '../../ui'
import { useCheckLegAgain, useReconcileLeg, useReleaseLocks } from './reconcileActions'
import type { ReconcileOutcome } from './reconcileActions'
import type { ConsoleScope } from './scope'
import './reconcile.css'

// The API has no "last recorded operation" for a leg, so the sentence is built from the step's `use` and the
// leg's service and version.
export function intendedOperation(leg: RunLeg, use: string): string {
  const target = `${leg.service}:${leg.version}`
  switch (use) {
    case 'deploy-ecs':
    case 'ecs-deploy':
      return `Update service to ${target}`
    case 'copy-config':
      return `Copy configuration for ${target}`
    case 'verify-health':
      return `Check ${target} is healthy`
    // The actions below deploy no version, so their legs have none and the sentence names the service alone.
    case 'ecs-restart':
      return `Restart ${leg.service} with a new deployment of the same task definition`
    case 'verify':
      return `Check that ${leg.service} is healthy and stays healthy`
    case 'ecs-shutdown':
      return `Shut ${leg.service} down (desired count 0) after recording its task count`
    case 'ecs-resume':
      return `Start ${leg.service} again at its recorded task count`
    case 's3-action':
      return `Copy or delete S3 objects for ${leg.service} (the run's plan lists the exact locations)`
    case 'run-code':
      return `Run the build code for ${leg.service} in a one-off task`
    case 's3-publish':
      return `Publish the built site for ${leg.service} to its bucket`
    case 'restore-publish':
      return `Put the previous site of ${leg.service} back in its bucket`
    case 'ec2-action':
      return `Start, stop or reboot the EC2 instances of ${leg.service} (check their state in the EC2 console)`
    // The sentence covers every do value, because the leg does not say which one the step runs.
    case 'rds-action':
      return `Stop, start, reboot or snapshot the RDS databases of ${leg.service} (check their state in the RDS console; for a snapshot, check whether a snapshot named yumdrake-<run id>-<database> exists)`
    case 'ssm-command':
      return `Run a command on the EC2 instances of ${leg.service} (look up the command in Systems Manager Run Command history by its comment "yumdrake run … leg …"; it may have run on some instances, and Yumdrake never sends it again)`
    case 'asg-action':
      return `Stop, start, resize or refresh the Auto Scaling groups of ${leg.service} (check the groups' sizes and instance refreshes in the EC2 console)`
    // The leg names only its service, not the node group or add-on, so the sentence names the service.
    case 'eks-nodegroup':
      return `Update the node group of ${leg.service} (check the node group's version, sizes and updates in the EKS console)`
    case 'eks-addon':
      return `Update the add-on of ${leg.service} (check the add-on's version and updates in the EKS console)`
    case 'ecr-promote':
      return `Copy the image of ${leg.service} into its repository (check the repository in the ECR console)`
    case 'events-rule':
      return `Disable or enable the EventBridge rules of ${leg.service} (check the rules' state and their yumdrake:resume tag in the EventBridge console)`
    case 'ecs-scale':
      return `Set the desired count and auto scaling bounds of ${leg.service} (the run's plan lists the numbers; check the service's present size)`
    case 'ecs-run-task':
      return `Start a one-off task of ${leg.service} (look in its cluster for a task tagged yumdrake:run and yumdrake:leg with this run and leg, and stop it if it still runs)`
    case 'log-check':
      return `Watch ${leg.service}'s log for matching lines (nothing is changed, so there is nothing to undo)`
    case 'lambda-deploy':
      return `Update the code of ${leg.service}'s Lambda function, publish a version and move its alias (check the function's code and alias in the Lambda console)`
    case 'lambda-invoke':
      return `Call ${leg.service}'s Lambda function (check its log in CloudWatch to see whether it ran: the call is never repeated)`
    case 'github-workflow':
      return `Start a GitHub workflow for ${leg.service} (open the workflow's runs in GitHub: if a run of it started by Yumdrake exists, the start went through and it must not be started again)`
    case 'http-request':
      return `Send an HTTP request for ${leg.service} (look at the other system to see whether it was received: the request is never sent again, and Check again only settles an answer that was recorded)`
    case 'restore-lambda':
      return `Point the alias of ${leg.service}'s Lambda function back (check where the alias points in the Lambda console)`
    case 'cf-origin':
      return `Switch the origin of a behaviour of ${leg.service}'s CloudFront distribution (check the behaviour's origin and the distribution's status in the CloudFront console)`
    case 'restore-cf-origin':
      return `Point the behaviour of ${leg.service}'s CloudFront distribution back at its previous origin (check the behaviour's origin in the CloudFront console)`
    case 'route53-record':
      return `Change the weights or alias target of a Route 53 record of ${leg.service} (check the record in the Route 53 console)`
    case 'restore-route53-record':
      return `Put the Route 53 record of ${leg.service} back as it was before the run (check the record in the Route 53 console)`
    case 'cf-invalidation':
      return `Invalidate the CloudFront cache for ${leg.service}`
    default:
      return `Run ${use || leg.step} for ${target}`
  }
}

type Pending = { kind: 'mark'; leg: RunLeg; outcome: ReconcileOutcome } | { kind: 'release' } | null

export function Reconcile({ run, onShowLog }: { run: RunDetail; onShowLog(scope: ConsoleScope): void }) {
  const me = useMe()
  const can = useCan()
  const canResolve = can('restore', { label: run.label, environment: run.environment, folderId: run.folder_id })
  const reconcile = useReconcileLeg(run.id)
  const checkAgain = useCheckLegAgain(run.id)
  const releaseLocks = useReleaseLocks(run.id)
  const [pending, setPending] = useState<Pending>(null)
  const [error, setError] = useState('')
  const [busyLeg, setBusyLeg] = useState<number | null>(null)

  const unknownLegs = run.legs.filter((leg) => leg.state === 'unknown')
  if (run.state !== 'needs_reconciliation' || unknownLegs.length === 0) return null

  const stepUse = (leg: RunLeg) => run.steps.find((step) => step.id === leg.step_id)?.use ?? ''
  const fail = (cause: Error) => setError(cause.message)

  const check = (leg: RunLeg) => {
    setError('')
    setBusyLeg(leg.id)
    checkAgain.mutate({ legId: leg.id }, { onError: fail, onSettled: () => setBusyLeg(null) })
  }

  const confirm = () => {
    const action = pending
    setPending(null)
    setError('')
    if (action?.kind === 'mark') {
      setBusyLeg(action.leg.id)
      reconcile.mutate({ legId: action.leg.id, outcome: action.outcome }, { onError: fail, onSettled: () => setBusyLeg(null) })
    } else if (action?.kind === 'release') {
      releaseLocks.mutate(undefined, { onError: fail })
    }
  }

  const columns: DataColumn<RunLeg>[] = [
    {
      key: 'service',
      header: 'Service',
      render: (leg) => <span className="reconcile-service">{leg.service}</span>,
    },
    { key: 'step', header: 'Step', render: (leg) => <span className="reconcile-mono">{leg.step}</span> },
    { key: 'intended', header: 'What was intended', render: (leg) => intendedOperation(leg, stepUse(leg)) },
    { key: 'detail', header: 'Why it is unknown', render: (leg) => leg.failure_detail || leg.failure_short || 'No detail recorded' },
    {
      key: 'actions',
      header: 'Actions',
      render: (leg) => (
        <div className="reconcile-actions">
          <Button size="sm" onClick={() => onShowLog({ kind: 'service', service: leg.service })}>
            Show its log
          </Button>
          {canResolve && (
            <>
              <Button size="sm" loading={busyLeg === leg.id && checkAgain.isPending} onClick={() => check(leg)}>
                Check again
              </Button>
              <Button size="sm" disabled={busyLeg === leg.id} onClick={() => setPending({ kind: 'mark', leg, outcome: 'succeeded' })}>
                Mark succeeded
              </Button>
              <Button size="sm" disabled={busyLeg === leg.id} onClick={() => setPending({ kind: 'mark', leg, outcome: 'failed' })}>
                Mark failed
              </Button>
            </>
          )}
        </div>
      ),
    },
  ]

  const dialog =
    pending?.kind === 'mark'
      ? {
          title: `Mark ${pending.leg.service} as ${pending.outcome}?`,
          body:
            pending.outcome === 'succeeded'
              ? `This records that ${pending.leg.step} for ${pending.leg.service} finished. Only do this after checking it in AWS.`
              : `This records that ${pending.leg.step} for ${pending.leg.service} did not finish. Only do this after checking it in AWS.`,
          confirmLabel: pending.outcome === 'succeeded' ? 'Mark succeeded' : 'Mark failed',
          danger: false,
        }
      : {
          title: 'Release locks without resolving?',
          body: 'The run will be marked failed and other runs may then touch these services, even though what happened to them is still unknown.',
          confirmLabel: 'Release locks',
          danger: true,
        }

  return (
    <section className="reconcile" aria-label="Unconfirmed outcomes">
      <Note tone="warning">Yumdrake could not confirm what happened to these. Check them in AWS, then say what happened.</Note>
      {error && <Note tone="error">{error}</Note>}
      <DataTable
        label="Services with an unknown outcome"
        columns={columns}
        rows={unknownLegs}
        rowKey={(leg) => leg.id}
        empty={null}
        minWidth={760}
      />
      {me.admin && (
        <div className="reconcile-release">
          <Button variant="danger" size="sm" loading={releaseLocks.isPending} onClick={() => setPending({ kind: 'release' })}>
            Release locks without resolving
          </Button>
        </div>
      )}
      <ConfirmDialog open={pending !== null} {...dialog} onConfirm={confirm} onCancel={() => setPending(null)} />
    </section>
  )
}
