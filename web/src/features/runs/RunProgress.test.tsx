import { render as renderBare, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactElement } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import type { RunDetail } from '../../api/types'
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
    const rows = within(table).getAllByRole('row').slice(1)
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

describe('the result of an ssm-command leg', () => {
  it('shows the command result inside the row of its leg and nowhere else', () => {
    const legs = standardLegs(['billing', 'web'], { revalidate: 'succeeded' }, ['run'])
    const built = buildRun({
      id: 902,
      job: 3,
      environment: 'hetzner-01',
      state: 'running',
      services: {},
      steps: [{ name: 'run', use: 'ssm-command' }],
      legs,
      requestedBy: { id: 3, name: 'Omer Katz' },
      createdAt: '2026-11-27T11:48:00Z',
      startedAt: '2026-11-27T11:50:00Z',
    })
    const run: RunDetail = {
      ...built,
      legs: built.legs.map((leg) =>
        leg.service === 'billing' && leg.step === 'run'
          ? { ...leg, ssm_command: { command_id: 'cmd-7f3a', instances: [{ id: 'i-0abc123', name: 'jump-1', status: 'Success', exit_code: 0 }] } }
          : leg,
      ),
    }
    render(<RunProgress run={run} scope={{ kind: 'step', step: 'run' }} onSelect={() => {}} />)
    const table = screen.getByRole('table', { name: 'run legs' })
    expect(within(table).getByRole('table', { name: 'Command cmd-7f3a' })).toHaveTextContent('i-0abc123')
    expect(within(table).getByText('web').closest('tr')).not.toHaveTextContent('Command')
  })
})

describe('the ECS rollout of an ecs-deploy leg', () => {
  it('renders the ECS rollout inside the row of its leg', () => {
    const legs = standardLegs(['billing', 'web'], { revalidate: 'succeeded' }, ['deploy'])
    const built = buildRun({
      id: 903,
      job: 3,
      environment: 'hetzner-01',
      state: 'running',
      services: {},
      steps: [{ name: 'deploy', use: 'ecs-deploy' }],
      legs,
      requestedBy: { id: 3, name: 'Omer Katz' },
      createdAt: '2026-11-27T11:48:00Z',
      startedAt: '2026-11-27T11:50:00Z',
    })
    const run: RunDetail = {
      ...built,
      legs: built.legs.map((leg) =>
        leg.service === 'billing' && leg.step === 'deploy'
          ? { ...leg, ecs_rollout: { strategy: 'BLUE_GREEN', bake_time_minutes: 5, status: 'IN_PROGRESS', stage: 'BAKE_TIME' } }
          : leg,
      ),
    }
    render(<RunProgress run={run} scope={{ kind: 'step', step: 'deploy' }} onSelect={() => {}} />)
    const table = screen.getByRole('table', { name: 'deploy legs' })
    expect(within(table).getByText('blue/green, bake time 5 min')).toBeInTheDocument()
    expect(within(table).getByText('IN_PROGRESS · stage BAKE_TIME')).toBeInTheDocument()
    expect(within(table).getByText('web').closest('tr')).not.toHaveTextContent('bake time')
  })
})

describe('the outputs of a step', () => {
  it.each([
    ['lists what each leg wrote, and nothing for a leg that wrote none', 901, 'build', 'run-code', { bundle: '3fa9c1', number: '42' }, 'Outputs: bundle=3fa9c1, number=42'],
    ['lists what a lambda-deploy leg gave, in the order of the leg', 902, 'deploy-fn', 'lambda-deploy', { version: '7', code_sha256: 'abc=' }, 'Outputs: version=7, code_sha256=abc='],
  ])('%s', (_name, id, stepName, use, outputs, text) => {
    const legs = standardLegs(['billing', 'web'], { revalidate: 'succeeded' }, [stepName])
    const run = buildRun({
      id,
      job: 3,
      environment: 'hetzner-01',
      state: 'running',
      services: {},
      steps: [{ name: stepName, use }],
      legs: legs.map((leg) => (leg.service === 'billing' ? { ...leg, state: 'succeeded' as const, outputs } : leg)),
      requestedBy: { id: 3, name: 'Omer Katz' },
      createdAt: '2026-11-27T11:48:00Z',
      startedAt: '2026-11-27T11:50:00Z',
    })
    render(<RunProgress run={run} scope={{ kind: 'step', step: stepName }} onSelect={() => {}} />)
    const rows = within(screen.getByRole('table', { name: `${stepName} legs` }))
    expect(rows.getByText('billing').closest('tr')).toHaveTextContent(text)
    expect(rows.getByText('web').closest('tr')).not.toHaveTextContent('Outputs')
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
