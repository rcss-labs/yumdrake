import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { Me, RunDetail, RunLeg } from '../../api/types'
import { renderApp } from '../../test/render'
import { runIds } from '../../test/fixtures'
import { delayNext, failNext, mockState, requests, viewerMe } from '../../test/server'
import { Reconcile, intendedOperation } from './Reconcile'

function unknownRun(): RunDetail {
  const run = mockState().runs.find((candidate) => candidate.id === runIds.needsReconciliation)
  if (!run) throw new Error('fixture run 106 is missing')
  return structuredClone(run)
}

const restorer: Me = { ...viewerMe, id: 20, name: 'Gal Grantee', grants: [{ action: 'restore', label: '', environment: '', folder_id: 0 }] }

async function renderPanel(run: RunDetail, me: Me | undefined, onShowLog = vi.fn()) {
  const view = renderApp(<Reconcile run={run} onShowLog={onShowLog} />, { me })
  await waitFor(() => expect(screen.queryByText("Loading your session")).not.toBeInTheDocument())
  return { ...view, onShowLog }
}

function rowOf(service: string) {
  return screen.getByRole('row', { name: new RegExp(service) })
}

describe('intendedOperation', () => {
  const leg = { service: 'billing', version: '', step: 'step' } as RunLeg

  it.each([
    ['ecs-restart', 'Restart billing with a new deployment of the same task definition'],
    ['verify', 'Check that billing is healthy and stays healthy'],
    ['ecs-shutdown', 'Shut billing down (desired count 0) after recording its task count'],
    ['ecs-resume', 'Start billing again at its recorded task count'],
    ['s3-action', "Copy or delete S3 objects for billing (the run's plan lists the exact locations)"],
    ['run-code', 'Run the build code for billing in a one-off task'],
    ['s3-publish', 'Publish the built site for billing to its bucket'],
    ['ecr-promote', 'Copy the image of billing into its repository (check the repository in the ECR console)'],
    ['cf-invalidation', 'Invalidate the CloudFront cache for billing'],
    ['ec2-action', "Start, stop or reboot the EC2 instances of billing (check their state in the EC2 console)"],
    ['rds-action', 'Stop, start, reboot or snapshot the RDS databases of billing (check their state in the RDS console; for a snapshot, check whether a snapshot named yumdrake-<run id>-<database> exists)'],
    ['ssm-command', 'Run a command on the EC2 instances of billing (look up the command in Systems Manager Run Command history by its comment "yumdrake run … leg …"; it may have run on some instances, and Yumdrake never sends it again)'],
    ['asg-action', "Stop, start, resize or refresh the Auto Scaling groups of billing (check the groups' sizes and instance refreshes in the EC2 console)"],
    ['eks-nodegroup', "Update the node group of billing (check the node group's version, sizes and updates in the EKS console)"],
    ['eks-addon', "Update the add-on of billing (check the add-on's version and updates in the EKS console)"],
    ['ecs-scale', "Set the desired count and auto scaling bounds of billing (the run's plan lists the numbers; check the service's present size)"],
    ['github-workflow', 'Start a GitHub workflow for billing (open the workflow\'s runs in GitHub: if a run of it started by Yumdrake exists, the start went through and it must not be started again)'],
    ['ecs-run-task', 'Start a one-off task of billing (look in its cluster for a task tagged yumdrake:run and yumdrake:leg with this run and leg, and stop it if it still runs)'],
    ['log-check', "Watch billing's log for matching lines (nothing is changed, so there is nothing to undo)"],
    ['lambda-deploy', "Update the code of billing's Lambda function, publish a version and move its alias (check the function's code and alias in the Lambda console)"],
    ['lambda-invoke', "Call billing's Lambda function (check its log in CloudWatch to see whether it ran: the call is never repeated)"],
    ['http-request', "Send an HTTP request for billing (look at the other system to see whether it was received: the request is never sent again, and Check again only settles an answer that was recorded)"],
    ['cf-origin', "Switch the origin of a behaviour of billing's CloudFront distribution (check the behaviour's origin and the distribution's status in the CloudFront console)"],
    ['restore-cf-origin', "Point the behaviour of billing's CloudFront distribution back at its previous origin (check the behaviour's origin in the CloudFront console)"],
    ['route53-record', 'Change the weights or alias target of a Route 53 record of billing (check the record in the Route 53 console)'],
    ['restore-route53-record', 'Put the Route 53 record of billing back as it was before the run (check the record in the Route 53 console)'],
    ['events-rule', "Disable or enable the EventBridge rules of billing (check the rules' state and their yumdrake:resume tag in the EventBridge console)"],
    ['restore-lambda', "Point the alias of billing's Lambda function back (check where the alias points in the Lambda console)"],
  ])('words %s without a version', (use, sentence) => {
    expect(intendedOperation(leg, use)).toBe(sentence)
  })

  it('still words a deploy with its version', () => {
    expect(intendedOperation({ ...leg, version: '1.9.3' }, 'ecs-deploy')).toBe('Update service to billing:1.9.3')
  })
})

describe('Reconcile', () => {
  it('shows a row per unknown leg with what was intended and why it is unknown', async () => {
    await renderPanel(unknownRun(), undefined)
    expect(screen.getByText(/could not confirm what happened/i)).toBeInTheDocument()
    const backend = rowOf('backend-api')
    expect(within(backend).getByText('deploy')).toBeInTheDocument()
    expect(within(backend).getByText('Update service to backend-api:1.9.3')).toBeInTheDocument()
    expect(within(backend).getByText(/runner stopped answering/)).toBeInTheDocument()
    expect(within(rowOf('billing')).getByText('Update service to billing:2.3.9')).toBeInTheDocument()
    // Legs that are not unknown get no row.
    expect(screen.getAllByRole('row')).toHaveLength(3)
  })

  it('opens the log of the leg service', async () => {
    const { onShowLog } = await renderPanel(unknownRun(), undefined)
    await userEvent.click(within(rowOf('billing')).getByRole('button', { name: 'Show its log' }))
    expect(onShowLog).toHaveBeenCalledWith({ kind: 'service', service: 'billing' })
  })

  it('checks a leg again without asking', async () => {
    await renderPanel(unknownRun(), undefined)
    await userEvent.click(within(rowOf('billing')).getByRole('button', { name: 'Check again' }))
    await waitFor(() => expect(requests.at(-1)?.path).toBe('/api/v1/runs/106/legs/10606/check-again'))
    expect(requests.at(-1)?.method).toBe('POST')
  })

  it.each([
    ['Mark succeeded', 'succeeded'],
    ['Mark failed', 'failed'],
  ])('%s asks first, naming the service, then posts the outcome and closes', async (button, outcome) => {
    await renderPanel(unknownRun(), undefined)
    await userEvent.click(within(rowOf('billing')).getByRole('button', { name: button }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText(new RegExp(`billing.*${outcome}`, 'i'))).toBeInTheDocument()
    expect(requests.filter((request) => request.path.endsWith('/reconcile'))).toHaveLength(0)
    await userEvent.click(within(dialog).getByRole('button', { name: button }))
    await waitFor(() => expect(requests.at(-1)?.path).toBe('/api/v1/runs/106/legs/10606/reconcile'))
    expect(requests.at(-1)?.body).toEqual({ outcome })
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('disables the Mark buttons of a leg while its request is pending', async () => {
    delayNext('POST', '/api/v1/runs/106/legs/10606/reconcile', 300)
    await renderPanel(unknownRun(), undefined)
    await userEvent.click(within(rowOf('billing')).getByRole('button', { name: 'Mark succeeded' }))
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Mark succeeded' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(within(rowOf('billing')).getByRole('button', { name: 'Mark succeeded' })).toBeDisabled()
    expect(within(rowOf('billing')).getByRole('button', { name: 'Mark failed' })).toBeDisabled()
    await waitFor(() => expect(requests.filter((request) => request.path.endsWith('/reconcile'))).toHaveLength(1))
    // Let the delayed answer arrive before the test ends: a request still waiting in the mock would otherwise
    // wake during a later test and take the failure that test queued for the same path.
    await waitFor(() => expect(within(rowOf('billing')).getByRole('button', { name: 'Mark succeeded' })).toBeEnabled())
  })

  it('posts nothing when the confirmation is dismissed', async () => {
    await renderPanel(unknownRun(), undefined)
    await userEvent.click(within(rowOf('billing')).getByRole('button', { name: 'Mark failed' }))
    await userEvent.click(screen.getByRole('button', { name: 'Go back' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(requests.filter((request) => request.method === 'POST')).toHaveLength(0)
  })

  it('shows the message of a 409 from the server and closes the dialog', async () => {
    failNext('POST', '/api/v1/runs/106/legs/10606/reconcile', 409, 'conflict', 'run is not in a state that allows this: it is succeeded')
    await renderPanel(unknownRun(), undefined)
    await userEvent.click(within(rowOf('billing')).getByRole('button', { name: 'Mark succeeded' }))
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Mark succeeded' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('run is not in a state that allows this: it is succeeded')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it.each([
    ['has no action buttons without restore, but still offers the log', viewerMe, 'Show its log', [/check again|mark succeeded|mark failed/i]],
    ['gives a person with restore the three buttons but not Release locks', restorer, 'Mark failed', []],
  ])('%s', async (_name, user, shownButton, hiddenButtons) => {
    await renderPanel(unknownRun(), user)
    expect(within(rowOf('billing')).getByRole('button', { name: shownButton })).toBeInTheDocument()
    for (const hidden of [...hiddenButtons, /release locks/i]) {
      expect(screen.queryByRole('button', { name: hidden })).not.toBeInTheDocument()
    }
  })

  it('lets an admin release the locks after a confirmation that says what follows', async () => {
    await renderPanel(unknownRun(), undefined)
    await userEvent.click(screen.getByRole('button', { name: 'Release locks without resolving' }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText(/marked failed/i)).toBeInTheDocument()
    expect(within(dialog).getByText(/other runs may then touch these services/i)).toBeInTheDocument()
    await userEvent.click(within(dialog).getByRole('button', { name: 'Release locks' }))
    await waitFor(() => expect(requests.at(-1)?.path).toBe('/api/v1/admin/runs/106/release-locks'))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('disappears when the next state event leaves no unknown leg, and stays while one remains', async () => {
    const run = unknownRun()
    const { rerender, container } = await renderPanel(run, undefined)
    const oneResolved: RunDetail = { ...run, legs: run.legs.map((leg) => (leg.id === 10605 ? { ...leg, state: 'succeeded' } : leg)) }
    act(() => rerender(<Reconcile run={oneResolved} onShowLog={vi.fn()} />))
    expect(screen.queryByRole('row', { name: /backend-api/ })).not.toBeInTheDocument()
    expect(rowOf('billing')).toBeInTheDocument()
    const allResolved: RunDetail = { ...run, state: 'partially_succeeded', legs: oneResolved.legs.map((leg) => (leg.id === 10606 ? { ...leg, state: 'failed' } : leg)) }
    act(() => rerender(<Reconcile run={allResolved} onShowLog={vi.fn()} />))
    expect(container).toBeEmptyDOMElement()
  })

  it('renders nothing when the run is not waiting for reconciliation', async () => {
    const { container } = await renderPanel({ ...unknownRun(), state: 'running' }, undefined)
    expect(container).toBeEmptyDOMElement()
  })
})
