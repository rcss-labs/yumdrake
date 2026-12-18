import { render as renderBare, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactElement } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import type { ECSRollout, RunDetail, RunLeg } from '../../api/types'
import { mockState, runIds } from '../../test/server'
import { buildRun, standardLegs } from '../../test/runFixtures'
import { RunProgress } from './RunProgress'
import { scopeFromSearch, wholeRun, type ConsoleScope } from './scope'

// Service names link to their pages, so the view needs a router.
const render = (ui: ReactElement) => renderBare(<MemoryRouter>{ui}</MemoryRouter>)

// Run 105: steps copy-config, deploy, verify over backend-api and billing; billing failed at copy-config and
// its later steps were skipped. Every finished leg took 15 seconds.
const runOf = (id: number): RunDetail => {
  const run = mockState().runs.find((candidate) => candidate.id === id)
  if (!run) throw new Error('no such run')
  return run
}
const run105 = () => runOf(runIds.partiallySucceeded)
const show = (scope: ConsoleScope, onSelect: (scope: ConsoleScope) => void = () => {}) =>
  render(<RunProgress run={run105()} scope={scope} onSelect={onSelect} />)
const view = () => screen.getByRole('group', { name: 'Progress view' })

describe('RunProgress', () => {
  it('opens By step for a step, Full log for the whole run, By service for a service', () => {
    const { unmount } = show({ kind: 'step', step: 'deploy' })
    expect(within(view()).getByRole('button', { name: 'By step' })).toHaveAttribute('aria-pressed', 'true')
    unmount()
    const second = show(wholeRun)
    expect(within(view()).getByRole('button', { name: 'Full log' })).toHaveAttribute('aria-pressed', 'true')
    second.unmount()
    show({ kind: 'service', service: 'billing' })
    expect(within(view()).getByRole('button', { name: 'By service' })).toHaveAttribute('aria-pressed', 'true')
  })

  it('lists the planning legs, then each step in run order with its action and how many legs are done', () => {
    show({ kind: 'step', step: 'deploy' })
    const steps = within(screen.getByRole('list', { name: 'Steps in run order' })).getAllByRole('button')
    expect(steps.map((step) => step.getAttribute('data-step'))).toEqual([':resolve', ':revalidate', 'copy-config', 'deploy', 'verify'])
    expect(steps[2]).toHaveTextContent('copy-config')
    expect(steps[2]).toHaveTextContent('1/2')
    expect(within(steps[2]!).getAllByTestId('leg-square')).toHaveLength(2)
  })

  it('lists the legs of the selected step, failed first, with when each started and how long it took', () => {
    show({ kind: 'step', step: 'copy-config' })
    const table = screen.getByRole('table', { name: 'copy-config legs' })
    const rows = within(table).getAllByRole('row').filter((row) => row.hasAttribute('data-service'))
    expect(rows.map((row) => row.getAttribute('data-service'))).toEqual(['billing', 'backend-api'])
    expect(rows[0]).toHaveTextContent('Failed')
    expect(rows[1]).toHaveTextContent('15s')
    expect(within(rows[0]!).getByRole('link', { name: 'billing service page' })).toHaveAttribute('href', '/services/billing')
  })

  it('shows the first step needing attention when the address names a step the run does not have', () => {
    show({ kind: 'step', step: 'no-such-step' })
    expect(screen.getByRole('table', { name: 'copy-config legs' })).toBeInTheDocument()
  })

  it('chooses a step, then one of its legs, then the step again', async () => {
    const onSelect = vi.fn()
    const { rerender } = show({ kind: 'step', step: 'copy-config' }, onSelect)
    await userEvent.click(screen.getByRole('button', { name: /^deploy/ }))
    expect(onSelect).toHaveBeenLastCalledWith({ kind: 'step', step: 'deploy' })
    await userEvent.click(screen.getByRole('button', { name: 'Show the log of billing in copy-config' }))
    expect(onSelect).toHaveBeenLastCalledWith({ kind: 'leg', step: 'copy-config', service: 'billing' })
    rerender(
      <MemoryRouter>
        <RunProgress run={run105()} scope={{ kind: 'leg', step: 'copy-config', service: 'billing' }} onSelect={onSelect} />
      </MemoryRouter>,
    )
    await userEvent.click(screen.getByRole('button', { name: 'Show the log of billing in copy-config' }))
    expect(onSelect).toHaveBeenLastCalledWith({ kind: 'step', step: 'copy-config' })
  })

  it('shows each service with one segment per step; a segment opens that leg and the name opens the service', async () => {
    const onSelect = vi.fn()
    show({ kind: 'service', service: 'billing' }, onSelect)
    const billing = screen.getByRole('row', { name: /billing/ })
    const segments = within(billing).getAllByRole('button', { name: /^billing in / })
    expect(segments.map((segment) => segment.getAttribute('aria-label'))).toEqual([
      'billing in copy-config: Failed, 15s',
      'billing in deploy: Skipped',
      'billing in verify: Skipped',
    ])
    await userEvent.click(segments[0]!)
    expect(onSelect).toHaveBeenLastCalledWith({ kind: 'leg', step: 'copy-config', service: 'billing' })
    await userEvent.click(within(screen.getByRole('row', { name: /backend-api/ })).getByRole('button', { name: 'backend-api' }))
    expect(onSelect).toHaveBeenLastCalledWith({ kind: 'service', service: 'backend-api' })
  })

  it('switches views: By service opens the first service, By step the first step needing attention, Full log the whole run', async () => {
    const onSelect = vi.fn()
    show(wholeRun, onSelect)
    await userEvent.click(within(view()).getByRole('button', { name: 'By service' }))
    expect(onSelect).toHaveBeenLastCalledWith({ kind: 'service', service: 'backend-api' })
    await userEvent.click(within(view()).getByRole('button', { name: 'By step' }))
    expect(onSelect).toHaveBeenLastCalledWith({ kind: 'step', step: 'copy-config' })
    await userEvent.click(within(view()).getByRole('button', { name: 'Full log' }))
    expect(onSelect).toHaveBeenLastCalledWith(wholeRun)
  })
})

describe('the details of a leg', () => {
  // One step over the given services; each service's leg takes the fields given for it.
  const runWith = (step: string, use: string, fields: Record<string, Partial<RunLeg>>): RunDetail => {
    const built = buildRun({
      id: 902,
      job: 3,
      environment: 'hetzner-01',
      state: 'running',
      services: {},
      steps: [{ name: step, use }],
      legs: standardLegs(Object.keys(fields), { revalidate: 'succeeded' }, [step]),
      requestedBy: { id: 3, name: 'Omer Katz' },
      createdAt: '2026-11-27T11:48:00Z',
      startedAt: '2026-11-27T11:50:00Z',
    })
    return { ...built, legs: built.legs.map((leg) => (leg.step === step ? { ...leg, ...fields[leg.service] } : leg)) }
  }
  const showStep = (run: RunDetail, step: string) => render(<RunProgress run={run} scope={{ kind: 'step', step }} onSelect={() => {}} />)
  const toggle = (service: string) => screen.queryByRole('button', { name: `Details of ${service}` })
  const rowOf = (service: string) => screen.getByRole('button', { name: new RegExp(`^Show the log of ${service} in `) }).closest('tr') as HTMLElement
  const rollout = (fields: Partial<ECSRollout> = {}): ECSRollout => ({ strategy: 'ROLLING', status: 'SUCCESSFUL', ...fields })

  it('keeps the ECS rollout and the outputs out of the row until its details are opened', async () => {
    const digest = `sha256:${'a7d5'.repeat(16)}`
    showStep(
      runWith('deploy', 'ecs-deploy', {
        billing: { state: 'succeeded', ecs_rollout: rollout(), outputs: { image_digest: digest, task_definition: 'billing:16' } },
        web: { state: 'pending' },
      }),
      'deploy',
    )
    expect(screen.queryByText(digest)).not.toBeInTheDocument()
    expect(screen.queryByText('Successful, rolling')).not.toBeInTheDocument()
    expect(toggle('web')).not.toBeInTheDocument()

    await userEvent.click(toggle('billing')!)
    expect(toggle('billing')).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByText('Successful, rolling')).toBeInTheDocument()
    expect(screen.getByText('Image').nextElementSibling).toHaveTextContent(digest)
    expect(screen.getByText('Task definition').nextElementSibling).toHaveTextContent('billing:16')
    expect(rowOf('billing')).not.toHaveTextContent(digest)

    await userEvent.click(toggle('billing')!)
    expect(screen.queryByText(digest)).not.toBeInTheDocument()
  })

  it('lists other outputs under their own names, in the order of the leg', async () => {
    showStep(runWith('build', 'run-code', { billing: { state: 'succeeded', outputs: { number: '42', bundle: '3fa9c1' } } }), 'build')
    await userEvent.click(toggle('billing')!)
    expect(screen.getAllByRole('term').map((term) => term.textContent)).toEqual(['number', 'bundle'])
    expect(screen.getByText('bundle').nextElementSibling).toHaveTextContent('3fa9c1')
  })

  it('copies an output', async () => {
    const user = userEvent.setup()
    showStep(runWith('build', 'run-code', { billing: { state: 'succeeded', outputs: { bundle: '3fa9c1' } } }), 'build')
    await user.click(toggle('billing')!)
    await user.click(screen.getByRole('button', { name: 'Copy bundle' }))
    expect(await navigator.clipboard.readText()).toBe('3fa9c1')
    expect(screen.getByRole('button', { name: 'Copy bundle' })).toHaveTextContent('Copied')
  })

  it('shows the result of an ssm-command leg in its details', async () => {
    showStep(
      runWith('run', 'ssm-command', {
        billing: { state: 'succeeded', ssm_command: { command_id: 'cmd-7f3a', instances: [{ id: 'i-0abc123', name: 'jump-1', status: 'Success', exit_code: 0 }] } },
      }),
      'run',
    )
    expect(screen.queryByText('i-0abc123')).not.toBeInTheDocument()
    await userEvent.click(toggle('billing')!)
    expect(screen.getByRole('table', { name: 'Command cmd-7f3a' })).toHaveTextContent('i-0abc123')
  })

  it.each<[string, Partial<RunLeg>, string]>([
    ['failed', { state: 'failed', failure_short: 'Tasks did not start' }, 'Tasks did not start'],
    ['was rolled back', { state: 'running', ecs_rollout: rollout({ status: 'ROLLBACK_IN_PROGRESS', rollback: { reason: 'Alarm web-5xx' } }) }, 'Alarm web-5xx'],
    ['tripped its circuit breaker', { state: 'running', ecs_rollout: rollout({ circuit_breaker: { status: 'TRIGGERED', failures: 3, threshold: 3 } }) }, 'Triggered: 3 of 3 failed tasks'],
    ['raised an alarm', { state: 'running', ecs_rollout: rollout({ alarms: { status: 'TRIGGERED', triggered: ['web-5xx'] } }) }, 'Triggered (web-5xx)'],
    ['waits at a pause hook', { state: 'running', ecs_rollout: rollout({ hooks: [{ id: 'approve', target_type: 'PAUSE', status: 'AWAITING_ACTION' }] }) }, 'Awaiting action'],
  ])('opens by itself for a leg that %s, and can be closed', async (_name, fields, text) => {
    showStep(runWith('deploy', 'ecs-deploy', { billing: fields }), 'deploy')
    expect(screen.getByText(text)).toBeInTheDocument()
    await userEvent.click(toggle('billing')!)
    expect(screen.queryByText(text)).not.toBeInTheDocument()
  })

  it('opens by itself for a terragrunt-apply leg that waits for its approval, and stays closed once applied', () => {
    const summary = { units: [{ unit: 'live/dev/vpc', add: 1, change: 0, destroy: 0, changes: [{ address: 'aws_vpc.main', actions: ['create'] }] }], add: 1, change: 0, destroy: 0 }
    showStep(
      runWith('apply', 'terragrunt-apply', {
        billing: { state: 'running', terragrunt: { phase: 'awaiting_approval', summary } },
        web: { state: 'succeeded', terragrunt: { phase: 'applied', summary } },
      }),
      'apply',
    )
    expect(toggle('billing')).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByText('Waiting for approval')).toBeInTheDocument()
    expect(toggle('web')).toHaveAttribute('aria-expanded', 'false')
  })

  it('opens by itself for a helm-upgrade leg that waits for its approval, and stays closed once done', () => {
    const summary = { add: 0, change: 1, remove: 0, resources: [{ change: 'change', kind: 'Deployment', namespace: 'shop', name: 'web' }] }
    const release = { cluster: 'prod-cluster', namespace: 'shop', release: 'web' }
    showStep(
      runWith('upgrade', 'helm-upgrade', {
        billing: { state: 'running', helm: { phase: 'awaiting_approval', summary, ...release } },
        web: { state: 'succeeded', helm: { phase: 'done', summary, ...release } },
      }),
      'upgrade',
    )
    expect(toggle('billing')).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByText('Waiting for approval')).toBeInTheDocument()
    expect(toggle('web')).toHaveAttribute('aria-expanded', 'false')
  })

  it('opens by itself for a k8s-apply leg that waits for its approval, and stays closed once done', () => {
    const view = { use: 'k8s-apply', cluster: 'prod-cluster', namespace: 'shop' }
    showStep(
      runWith('apply', 'k8s-apply', {
        billing: { state: 'running', k8s: { phase: 'awaiting_approval', ...view } },
        web: { state: 'succeeded', k8s: { phase: 'done', ...view } },
      }),
      'apply',
    )
    expect(toggle('billing')).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByText('Waiting for approval')).toBeInTheDocument()
    expect(toggle('web')).toHaveAttribute('aria-expanded', 'false')
  })

  it('stays closed for a restore that had ECS roll back, which is what was asked for', () => {
    showStep(runWith('deploy', 'ecs-deploy', { billing: { state: 'succeeded', ecs_rollout: rollout({ via: 'ecs-rollback', status: 'ROLLBACK_SUCCESSFUL' }) } }), 'deploy')
    expect(toggle('billing')).toHaveAttribute('aria-expanded', 'false')
    expect(rowOf('billing')).not.toHaveTextContent('rolled back')
  })

  it('says on the row itself what stage a running rollout is in, that it was rolled back, or that it needs action', () => {
    showStep(
      runWith('deploy', 'ecs-deploy', {
        api: { state: 'running', ecs_rollout: rollout({ status: 'IN_PROGRESS', stage: 'BAKE_TIME' }) },
        billing: { state: 'failed', ecs_rollout: rollout({ status: 'ROLLBACK_SUCCESSFUL' }) },
        web: { state: 'running', ecs_rollout: rollout({ status: 'IN_PROGRESS', hooks: [{ id: 'approve', status: 'AWAITING_ACTION' }] }) },
        worker: { state: 'succeeded', ecs_rollout: rollout({ stage: 'CLEAN_UP' }) },
      }),
      'deploy',
    )
    expect(rowOf('api')).toHaveTextContent('baking')
    expect(rowOf('billing')).toHaveTextContent('rolled back')
    expect(rowOf('web')).toHaveTextContent('needs action')
    expect(rowOf('worker')).not.toHaveTextContent('cleaning up')
  })

  it('opens and closes the details of every leg at once', async () => {
    const done = (name: string): Partial<RunLeg> => ({ state: 'succeeded', outputs: { bundle: name } })
    showStep(runWith('build', 'run-code', { billing: done('b-1'), web: done('w-1') }), 'build')
    await userEvent.click(screen.getByRole('button', { name: 'Expand all' }))
    expect(screen.getByText('b-1')).toBeInTheDocument()
    expect(screen.getByText('w-1')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Collapse all' }))
    expect(screen.queryByText('b-1')).not.toBeInTheDocument()
  })
})

describe('a step that is tried again', () => {
  // check may have 3 tries. billing waits for try 2, web is running its third, orders passed on its second, api on its first.
  const retried = (): RunDetail => {
    const legs = standardLegs(['billing', 'web', 'orders', 'api'], { revalidate: 'succeeded' }, ['check'])
    const stateOf: Record<string, { state: 'pending' | 'running' | 'succeeded'; try: number; retryAt?: string }> = {
      billing: { state: 'pending', try: 2, retryAt: new Date(Date.now() + 270_000).toISOString() },
      web: { state: 'running', try: 3 },
      orders: { state: 'succeeded', try: 2 },
      api: { state: 'succeeded', try: 1 },
    }
    return buildRun({
      id: 900,
      job: 3,
      environment: 'hetzner-01',
      state: 'running',
      services: {},
      steps: [{ name: 'check', use: 'verify', retryAttempts: 3 }],
      legs: legs.map((leg) => (stateOf[leg.service ?? ''] ? { ...leg, ...stateOf[leg.service ?? ''] } : leg)),
      requestedBy: { id: 3, name: 'Omer Katz' },
      createdAt: '2026-11-27T11:48:00Z',
      startedAt: '2026-11-27T11:50:00Z',
    })
  }
  const rowOf = (service: string) => within(screen.getByRole('table', { name: 'check legs' })).getByText(service).closest('tr') as HTMLElement

  it('says which try a leg is on while it waits or runs, and on which try it succeeded', () => {
    render(<RunProgress run={retried()} scope={{ kind: 'step', step: 'check' }} onSelect={() => {}} />)
    expect(rowOf('billing')).toHaveTextContent('try 2 of 3, starts in 5m')
    expect(rowOf('web')).not.toHaveTextContent('starts in')
    expect(rowOf('web')).toHaveTextContent('try 3 of 3')
    expect(rowOf('orders')).toHaveTextContent('succeeded on try 2')
    expect(rowOf('orders')).not.toHaveTextContent('try 2 of 3')
  })

  it('says nothing about tries for a leg that succeeded at once or a step without retry', () => {
    render(<RunProgress run={retried()} scope={{ kind: 'step', step: 'check' }} onSelect={() => {}} />)
    expect(rowOf('api')).not.toHaveTextContent(/try/i)
    const { unmount } = show({ kind: 'step', step: 'copy-config' })
    expect(screen.getByRole('table', { name: 'copy-config legs' })).not.toHaveTextContent(/try \d/i)
    unmount()
  })
})

describe('the scope in the address', () => {
  it('is one leg when both a step and a service are given', () => {
    expect(scopeFromSearch(new URLSearchParams('step=deploy&service=billing'))).toEqual({ kind: 'leg', step: 'deploy', service: 'billing' })
    expect(scopeFromSearch(new URLSearchParams('step=deploy'))).toEqual({ kind: 'step', step: 'deploy' })
    expect(scopeFromSearch(new URLSearchParams('service=billing'))).toEqual({ kind: 'service', service: 'billing' })
  })
})
