import { act, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useEffect } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { LegKind, LegState, RunDetail, RunLeg, RunState, RunWait } from '../../api/types'
import { buildRun } from '../../test/runFixtures'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { RunTimeline } from './RunTimeline'

const CREATED = '2026-12-12T10:00:00Z'
const at = (seconds: number) => new Date(Date.parse(CREATED) + seconds * 1000).toISOString()

interface LegSeed {
  id: number
  step: string
  service?: string
  state: LegState
  queuedAt?: string
  startedAt?: string
  finishedAt?: string
  failure?: string
}

// The legs are built by hand so their times are exact.
function makeRun({ state = 'succeeded', legs = [], waits = [] }: { state?: RunState; legs?: LegSeed[]; waits?: RunWait[] } = {}): RunDetail {
  const skeleton = buildRun({
    id: 41,
    job: 1,
    environment: 'prod-01',
    state,
    services: { 'backend-api': '1.2.0' },
    legs: [],
    requestedBy: { id: 1, name: 'Test User' },
    createdAt: CREATED,
    startedAt: CREATED,
    finishedAt: state === 'succeeded' ? at(100) : null,
    steps: [{ name: 'deploy', use: 'ecs-deploy' }],
  })
  const built = legs.map((seed): RunLeg => {
    const isStep = seed.step !== 'resolve'
    return {
      id: seed.id,
      step_id: isStep ? (skeleton.steps.find((step) => step.name === seed.step)?.id ?? null) : null,
      step: isStep ? seed.step : '',
      kind: (isStep ? 'step' : seed.step) as LegKind,
      service: seed.service ?? '',
      version: '',
      state: seed.state,
      attempt: 1,
      try: 1,
      retry_at: null,
      batch: 0,
      cancel_requested: false,
      failure_short: seed.failure ?? '',
      failure_detail: '',
      queued_at: seed.queuedAt ?? null,
      started_at: seed.startedAt ?? null,
      finished_at: seed.finishedAt ?? null,
    }
  })
  return { ...skeleton, legs: built, waits }
}

const finishedRun = () =>
  makeRun({
    legs: [
      { id: 1, step: 'resolve', state: 'succeeded', startedAt: at(0), finishedAt: at(5) },
      { id: 2, step: 'deploy', service: 'backend-api', state: 'failed', queuedAt: at(5), startedAt: at(10), finishedAt: at(50), failure: 'task failed to start' },
    ],
    waits: [{ kind: 'lock', reason: 'waiting for run #9', step_id: null, batch: 0, started_at: at(0), ended_at: at(10) }],
  })

// No session or server is needed: the timeline only reads the run it is given and the address.
const searches: string[] = []
function Address() {
  const { search } = useLocation()
  useEffect(() => {
    searches.push(search)
  }, [search])
  return null
}
const currentSearch = () => searches[searches.length - 1]
function show(run: RunDetail, route = '/runs/41?timeline=1') {
  render(
    <MemoryRouter initialEntries={[route]}>
      <Address />
      <RunTimeline run={run} />
    </MemoryRouter>,
  )
}

const bars = () => within(screen.getByRole('group', { name: /Run timeline chart/ })).getAllByRole('img')

describe('RunTimeline', () => {
  afterEach(() => {
    vi.useRealTimers()
  })

  it('is closed by default and opens with Show timeline', async () => {
    show(finishedRun(), '/runs/41?keep=me')
    const button = screen.getByRole('button', { name: 'Show timeline' })
    expect(button).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('group', { name: /Run timeline chart/ })).not.toBeInTheDocument()

    await userEvent.click(button)

    expect(screen.getByRole('button', { name: 'Hide timeline' })).toHaveAttribute('aria-expanded', 'true')
    expect(currentSearch()).toBe('?keep=me&timeline=1')
    expect(screen.getByRole('group', { name: /Run timeline chart/ })).toBeInTheDocument()

    await userEvent.click(screen.getByRole('button', { name: 'Hide timeline' }))
    expect(currentSearch()).toBe('?keep=me')
  })

  it('opens from the address', () => {
    show(finishedRun())
    expect(screen.getByRole('button', { name: 'Hide timeline' })).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByRole('group', { name: 'Timeline view' })).toBeInTheDocument()
  })

  it('draws a bar per leg with the state tone', () => {
    show(finishedRun())
    const resolveBar = screen.getByRole('img', { name: /^Resolve: Succeeded, .* to .* \(5s\)\.$/ })
    expect(resolveBar).toHaveAttribute('data-tone', 'ok')
    const failedBar = screen.getByRole('img', { name: /^deploy · backend-api: Failed, .*\(40s\)\. Task failed to start\.$/ })
    expect(failedBar).toHaveAttribute('data-tone', 'bad')
    expect(screen.getByText('deploy · backend-api')).toBeInTheDocument()
  })

  it('draws run-level waits on a Run row with their kind', () => {
    show(finishedRun())
    const wait = screen.getByRole('img', { name: /^Run: Waiting: Lock/ })
    expect(wait).toHaveAttribute('data-wait', 'lock')
    expect(screen.getByText('Run')).toBeInTheDocument()
  })

  it('shows the tooltip with the reason on focus and on hover, and hides it on Escape', async () => {
    show(finishedRun())
    const wait = screen.getByRole('img', { name: /^Run: Waiting: Lock/ })
    const tipOf = () => document.querySelector('.tl-tip')
    expect(tipOf()).toBeNull()

    act(() => wait.focus())
    const tip = tipOf()!
    expect(tip).toHaveAttribute('aria-hidden', 'true')
    expect(tip).toHaveTextContent('Run')
    expect(tip).toHaveTextContent('Waiting: Lock')
    expect(tip).toHaveTextContent('Waiting for run #9.')
    expect(wait).not.toHaveAttribute('aria-describedby')

    await userEvent.keyboard('{Escape}')
    expect(tipOf()).toBeNull()

    act(() => wait.blur())
    await userEvent.hover(screen.getByRole('img', { name: /^deploy · backend-api: Failed/ }))
    expect(tipOf()).toHaveTextContent('Task failed to start.')
    await userEvent.unhover(screen.getByRole('img', { name: /^deploy · backend-api: Failed/ }))
    expect(tipOf()).toBeNull()
  })

  it('moves focus between bars with the arrow keys, Home and End, keeping one tab stop', async () => {
    show(finishedRun())
    const all = bars()
    // Reading order: the Run row's wait, the resolve leg, then the deploy leg's queued bar and its run bar.
    expect(all).toHaveLength(4)
    expect(all.filter((bar) => bar.tabIndex === 0)).toEqual([all[0]])

    act(() => all[0]!.focus())
    await userEvent.keyboard('{ArrowRight}')
    expect(all[1]).toHaveFocus()
    await userEvent.keyboard('{ArrowDown}')
    expect(all[2]).toHaveFocus()
    expect(all.filter((bar) => bar.tabIndex === 0)).toEqual([all[2]])
    await userEvent.keyboard('{End}')
    expect(all[3]).toHaveFocus()
    await userEvent.keyboard('{ArrowRight}')
    expect(all[3]).toHaveFocus()
    await userEvent.keyboard('{ArrowLeft}')
    expect(all[2]).toHaveFocus()
    await userEvent.keyboard('{ArrowUp}')
    expect(all[1]).toHaveFocus()
    await userEvent.keyboard('{Home}')
    expect(all[0]).toHaveFocus()
    expect(all.filter((bar) => bar.tabIndex === 0)).toEqual([all[0]])
  })

  it('shows the same bars as a table', async () => {
    show(finishedRun())
    await userEvent.click(screen.getByRole('button', { name: 'Table' }))
    expect(screen.queryByRole('group', { name: /Run timeline chart/ })).not.toBeInTheDocument()
    const table = screen.getByRole('table', { name: 'Run timeline as a table' })
    expect(within(table).getAllByRole('columnheader').map((cell) => cell.textContent)).toEqual(['Row', 'What', 'Start', 'End', 'Duration', 'Reason'])
    const rows = within(table).getAllByRole('row').slice(1)
    expect(rows).toHaveLength(4)
    expect(within(rows[0]!).getAllByRole('cell').map((cell) => cell.textContent)).toEqual([
      'Run',
      'Waiting: Lock',
      expect.stringMatching(/^\d\d:\d\d:\d\d$/),
      expect.stringMatching(/^\d\d:\d\d:\d\d$/),
      '10s',
      'waiting for run #9',
    ])
    expect(within(rows[3]!).getAllByRole('cell')[5]).toHaveTextContent('task failed to start')
  })

  it('does not build the timeline or tick while closed', () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] })
    const run = makeRun({ state: 'running', legs: [{ id: 1, step: 'resolve', state: 'running', startedAt: at(0) }] })
    show(run, '/runs/41')
    expect(vi.getTimerCount()).toBe(0)
  })

  it('does not put the panel layout on the tooltip', () => {
    show(finishedRun())
    act(() => screen.getByRole('img', { name: /^Run: Waiting: Lock/ }).focus())
    expect(document.querySelector('.tl-tip')?.closest('.tl-panel')).not.toBeNull()
    expect(document.querySelector('.tl-tip')).not.toHaveClass('tl-panel')
  })

  it('says nothing has started for a planned run', () => {
    show(makeRun({ state: 'planned' }))
    expect(screen.getByText('Nothing has started yet.')).toBeInTheDocument()
    expect(screen.queryByRole('group', { name: /Run timeline chart/ })).not.toBeInTheDocument()
  })

  it('grows an open bar as time passes on a live run', () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] })
    vi.setSystemTime(Date.parse(at(60)))
    const run = makeRun({
      state: 'running',
      legs: [
        { id: 1, step: 'resolve', state: 'succeeded', startedAt: at(0), finishedAt: at(10) },
        { id: 2, step: 'deploy', service: 'backend-api', state: 'running', queuedAt: at(10), startedAt: at(10) },
      ],
    })
    show(run)
    const running = screen.getByRole('img', { name: /^deploy · backend-api: Running, .* to now/ })
    expect(running).toHaveAttribute('data-open')
    const widthBefore = parseFloat(running.style.width)

    act(() => {
      vi.advanceTimersByTime(60_000)
    })

    expect(parseFloat(screen.getByRole('img', { name: /^deploy · backend-api: Running, .* to now/ }).style.width)).toBeGreaterThan(widthBefore)
  })
})
