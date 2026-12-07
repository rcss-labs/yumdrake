import { act, render as renderBare, screen, within } from '@testing-library/react'
import type { ReactElement } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { LegState, RunDetail } from '../../api/types'
import { buildRun, standardLegs } from '../../test/runFixtures'
import { RunProgress } from './RunProgress'

const render = (ui: ReactElement) => renderBare(<MemoryRouter>{ui}</MemoryRouter>)

// Eight services make four batches of two; the step is "deploy".
const services = ['api', 'web', 'worker', 'cron', 'mailer', 'billing', 'orders', 'search']

interface BatchedOptions {
  size?: number
  wait?: number
  nextBatchAt?: string
  /** The first batch did not fully succeed: its later batches were skipped as not started. */
  stopped?: boolean
}

// The run is running (not final), so the countdown ticks. Batch 1 has succeeded and the rest are pending,
// unless the run was stopped after batch 1.
function batchedRun({ size = 2, wait = 120, nextBatchAt, stopped = false }: BatchedOptions = {}): RunDetail {
  const batches = Math.ceil(services.length / size)
  const batchOf = (service: string) => Math.floor(services.indexOf(service) / size) + 1
  const states: Record<string, LegState> = {}
  for (const service of services) {
    const batch = batchOf(service)
    if (batch === 1) states[service] = stopped && service === 'api' ? 'failed' : 'succeeded'
    else states[service] = stopped ? 'skipped' : 'pending'
  }
  const legs = standardLegs(services, { revalidate: 'succeeded', perStep: { deploy: states } }, ['deploy']).map((leg) =>
    leg.step === 'deploy' && states[leg.service ?? ''] === 'skipped'
      ? { ...leg, short: `not started: batch ${batchOf(leg.service ?? '')} of ${batches}, batch 1 did not fully succeed` }
      : leg,
  )
  const run = buildRun({
    id: 910,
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
  const step = run.steps.find((candidate) => candidate.name === 'deploy')!
  Object.assign(step, { batch_size: size, batch_wait: wait, batches, next_batch_at: nextBatchAt ?? null })
  for (const leg of run.legs) if (leg.step === 'deploy') leg.batch = batchOf(leg.service)
  return run
}

const show = (run: RunDetail) => render(<RunProgress run={run} scope={{ kind: 'step', step: 'deploy' }} onSelect={() => {}} />)
const legsTable = () => screen.getByRole('table', { name: 'deploy legs' })
const rowOf = (service: string) => within(legsTable()).getByText(service).closest('tr') as HTMLElement

afterEach(() => {
  vi.useRealTimers()
})

describe('a batched step on the run page', () => {
  it('says the batch size and the wait between batches in the step header', () => {
    show(batchedRun({ wait: 120 }))
    expect(screen.getByText('in batches of 2, 2m between')).toBeInTheDocument()
  })

  it.each([
    [90, 'in batches of 2, 90s between'],
    [3600, 'in batches of 2, 1h between'],
  ])('formats a wait of %i seconds as %s', (wait, header) => {
    show(batchedRun({ wait }))
    expect(screen.getByText(header)).toBeInTheDocument()
  })

  it('leaves the wait out of the step header when the step waits 0 seconds', () => {
    show(batchedRun({ wait: 0 }))
    expect(screen.getByText('in batches of 2')).toBeInTheDocument()
    expect(screen.queryByText(/between/)).not.toBeInTheDocument()
  })

  it('groups the legs under a heading for each batch, in batch order', () => {
    show(batchedRun())
    const sequence = within(legsTable())
      .getAllByRole('row')
      .slice(1)
      .map((row) => row.getAttribute('data-service') ?? row.textContent?.match(/Batch \d of \d/)?.[0])
    expect(sequence).toEqual([
      'Batch 1 of 4',
      'api',
      'web',
      'Batch 2 of 4',
      'worker',
      'cron',
      'Batch 3 of 4',
      'mailer',
      'billing',
      'Batch 4 of 4',
      'orders',
      'search',
    ])
  })

  it('says when the next batch starts and counts the time down while the run is not final', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-11-27T12:00:00Z'))
    show(batchedRun({ nextBatchAt: '2026-11-27T12:01:40Z' }))
    expect(screen.getByText('batch 2 of 4 starts in 1m 40s')).toBeInTheDocument()
    act(() => {
      vi.advanceTimersByTime(60_000)
    })
    expect(screen.getByText('batch 2 of 4 starts in 40s')).toBeInTheDocument()
  })

  it('shows a skipped leg with its failure text', () => {
    show(batchedRun({ stopped: true }))
    expect(rowOf('worker')).toHaveTextContent('not started: batch 2 of 4, batch 1 did not fully succeed')
  })

  it('says in the step header where the run stopped', () => {
    show(batchedRun({ stopped: true }))
    expect(screen.getByText('stopped at batch 2 of 4')).toBeInTheDocument()
  })

  it('shows no batch heading, header text or countdown for a step that is one batch', () => {
    show(batchedRun({ size: 8 }))
    expect(screen.queryByText(/in batches of/)).not.toBeInTheDocument()
    expect(screen.queryByText(/^Batch \d of/)).not.toBeInTheDocument()
    expect(screen.queryByText(/starts in/)).not.toBeInTheDocument()
  })
})
