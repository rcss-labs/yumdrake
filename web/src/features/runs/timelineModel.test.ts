import { describe, expect, it } from 'vitest'
import type { LegKind, LegState, RunDetail, RunLeg, RunState, RunWait } from '../../api/types'
import { buildRun } from '../../test/runFixtures'
import { barText, buildTimeline, percentOf, type Timeline, type TimelineBar } from './timelineModel'

const CREATED = '2026-12-12T10:00:00Z'
const at = (seconds: number) => new Date(Date.parse(CREATED) + seconds * 1000).toISOString()
const NOW = Date.parse(at(600))

interface LegSeed {
  id: number
  /** A step name, or 'resolve' or 'revalidate'. */
  step: string
  service?: string
  state: LegState
  batch?: number
  queuedAt?: string
  startedAt?: string
  finishedAt?: string
  failure?: string
}

interface RunOptions {
  state?: RunState
  finishedAt?: string
  legs?: LegSeed[]
  waits?: RunWait[]
}

// The run's steps are copy-config (position 1) then deploy (position 2); the legs are built by hand so their times are exact.
function makeRun({ state = 'running', finishedAt, legs = [], waits }: RunOptions = {}): RunDetail {
  const skeleton = buildRun({
    id: 41,
    job: 1,
    environment: 'prod-01',
    state,
    services: { 'backend-api': '1.2.0', billing: '3.0.1' },
    legs: [],
    requestedBy: { id: 1, name: 'Test User' },
    createdAt: CREATED,
    startedAt: CREATED,
    finishedAt,
    steps: [
      { name: 'copy-config', use: 'copy-config' },
      { name: 'deploy', use: 'ecs-deploy' },
    ],
  })
  return { ...skeleton, legs: legs.map((seed) => legOf(seed, skeleton)), waits }
}

function legOf(seed: LegSeed, run: RunDetail): RunLeg {
  const isStep = seed.step !== 'resolve' && seed.step !== 'revalidate'
  return {
    id: seed.id,
    step_id: isStep ? (run.steps.find((step) => step.name === seed.step)?.id ?? null) : null,
    step: isStep ? seed.step : '',
    kind: (isStep ? 'step' : seed.step) as LegKind,
    service: seed.service ?? '',
    version: '',
    state: seed.state,
    attempt: 1,
    try: 1,
    retry_at: null,
    batch: seed.batch ?? 0,
    cancel_requested: false,
    failure_short: seed.failure ?? '',
    failure_detail: '',
    queued_at: seed.queuedAt ?? null,
    started_at: seed.startedAt ?? null,
    finished_at: seed.finishedAt ?? null,
  }
}

function waitOf(overrides: Partial<RunWait> & Pick<RunWait, 'kind' | 'started_at'>): RunWait {
  return { reason: '', step_id: null, batch: 0, ended_at: null, ...overrides }
}

function rowOf(timeline: Timeline, key: string) {
  const row = timeline.rows.find((candidate) => candidate.key === key)
  if (!row) throw new Error(`no row ${key}`)
  return row
}

describe('buildTimeline', () => {
  it('puts run-level waits in a Run row first', () => {
    const run = makeRun({
      legs: [{ id: 1, step: 'resolve', state: 'succeeded', startedAt: at(0), finishedAt: at(5) }],
      waits: [
        waitOf({ kind: 'approval', reason: 'Waiting for run #40', started_at: at(0), ended_at: at(60) }),
        waitOf({ kind: 'lock', reason: 'Lock held by run #39', started_at: at(60), ended_at: at(90) }),
      ],
    })

    const timeline = buildTimeline(run, NOW)

    expect(timeline.rows[0]).toMatchObject({ key: 'run', label: 'Run', detail: '', legId: null })
    expect(rowOf(timeline, 'run').bars.map((bar) => [bar.id, bar.kind, bar.waitKind, bar.label])).toEqual([
      ['wait-0-run', 'wait', 'approval', 'Waiting: Approval'],
      ['wait-1-run', 'wait', 'lock', 'Waiting: Lock'],
    ])
    expect(timeline.rows.map((row) => row.key)).toEqual(['run', 'leg-1'])
  })

  it('has no Run row when the run waited for nothing run-wide', () => {
    const run = makeRun({
      legs: [{ id: 1, step: 'resolve', state: 'succeeded', startedAt: at(0), finishedAt: at(5) }],
    })

    expect(buildTimeline(run, NOW).rows.some((row) => row.key === 'run')).toBe(false)
  })

  it('orders legs: resolve, revalidate, then steps by position, then service order', () => {
    const run = makeRun({
      legs: [
        { id: 11, step: 'deploy', service: 'billing', state: 'pending' },
        { id: 10, step: 'deploy', service: 'backend-api', state: 'pending' },
        { id: 12, step: 'copy-config', service: 'backend-api', state: 'pending' },
        { id: 13, step: 'revalidate', state: 'pending' },
        { id: 14, step: 'resolve', state: 'succeeded' },
      ],
    })

    const rows = buildTimeline(run, NOW).rows

    expect(rows.map((row) => row.key)).toEqual(['leg-14', 'leg-13', 'leg-12', 'leg-11', 'leg-10'])
    expect(rows.map((row) => row.label)).toEqual(['Resolve', 'Revalidate', 'copy-config · backend-api', 'deploy · billing', 'deploy · backend-api'])
    expect(rows.map((row) => row.detail)).toEqual(['Succeeded', 'Not started', 'Not started', 'Not started', 'Not started'])
  })

  it('draws a queued bar and a leg bar for a finished leg', () => {
    const run = makeRun({
      legs: [
        {
          id: 20,
          step: 'deploy',
          service: 'backend-api',
          state: 'failed',
          queuedAt: at(100),
          startedAt: at(120),
          finishedAt: at(150),
          failure: 'Health check failed',
        },
      ],
    })

    const row = rowOf(buildTimeline(run, NOW), 'leg-20')

    expect(row.label).toBe('deploy · backend-api')
    expect(row.detail).toBe('Failed')
    expect(row.bars).toEqual<TimelineBar[]>([
      {
        id: 'queued-20',
        kind: 'queued',
        state: 'failed',
        start: Date.parse(at(100)),
        end: Date.parse(at(120)),
        open: false,
        label: 'Queued',
        reason: '',
      },
      {
        id: 'leg-20',
        kind: 'leg',
        state: 'failed',
        start: Date.parse(at(120)),
        end: Date.parse(at(150)),
        open: false,
        label: 'Failed',
        reason: 'Health check failed',
      },
    ])
  })

  it('ends open bars at now and marks them open', () => {
    const run = makeRun({
      legs: [
        { id: 30, step: 'deploy', service: 'backend-api', state: 'queued', queuedAt: at(100) },
        { id: 31, step: 'deploy', service: 'billing', state: 'running', queuedAt: at(100), startedAt: at(200) },
      ],
      waits: [waitOf({ kind: 'capacity', reason: 'No free runners', started_at: at(0) })],
    })

    const timeline = buildTimeline(run, NOW)
    const queued = rowOf(timeline, 'leg-30').bars[0]
    const running = rowOf(timeline, 'leg-31').bars.find((bar) => bar.kind === 'leg')
    const waiting = rowOf(timeline, 'run').bars[0]

    expect(queued).toMatchObject({ id: 'queued-30', open: true, end: NOW })
    expect(running).toMatchObject({ id: 'leg-31', open: true, end: NOW, label: 'Running' })
    expect(waiting).toMatchObject({ id: 'wait-0-run', open: true, end: NOW, waitKind: 'capacity', label: 'Waiting: Capacity' })
  })

  it('puts a wave wait on the rows of the legs of that wave only', () => {
    const run = makeRun({
      legs: [
        { id: 40, step: 'deploy', service: 'backend-api', state: 'succeeded', batch: 1, startedAt: at(10), finishedAt: at(50) },
        { id: 41, step: 'deploy', service: 'billing', state: 'pending', batch: 2 },
      ],
    })
    const deploy = run.steps.find((step) => step.name === 'deploy')
    if (!deploy) throw new Error('no deploy step')
    const withWave: RunDetail = {
      ...run,
      waits: [waitOf({ kind: 'wave', reason: 'Waiting for batch 2', step_id: deploy.id, batch: 2, started_at: at(60), ended_at: at(160) })],
    }

    const timeline = buildTimeline(withWave, NOW)

    expect(timeline.rows.some((row) => row.key === 'run')).toBe(false)
    expect(rowOf(timeline, 'leg-40').bars.some((bar) => bar.kind === 'wait')).toBe(false)
    expect(rowOf(timeline, 'leg-41').bars.map((bar) => [bar.id, bar.waitKind])).toEqual([['wait-0-41', 'wave']])
  })

  it('gives a pending leg a row without bars', () => {
    const run = makeRun({
      legs: [{ id: 50, step: 'deploy', service: 'backend-api', state: 'pending' }],
    })

    expect(rowOf(buildTimeline(run, NOW), 'leg-50').bars).toEqual([])
  })

  it('stretches the axis to now while the run is live and stops at finished_at when final', () => {
    const legs: LegSeed[] = [{ id: 60, step: 'deploy', service: 'backend-api', state: 'succeeded', startedAt: at(30), finishedAt: at(90) }]

    const live = buildTimeline(makeRun({ legs }), NOW)
    expect(live.start).toBe(Date.parse(CREATED))
    expect(live.end).toBe(NOW)

    const final = buildTimeline(makeRun({ state: 'succeeded', finishedAt: at(300), legs }), NOW)
    expect(final.start).toBe(Date.parse(CREATED))
    expect(final.end).toBe(Date.parse(at(300)))
  })

  it('ends stray open bars of a finished run at finished_at', () => {
    const run = makeRun({
      state: 'succeeded',
      finishedAt: at(300),
      legs: [{ id: 70, step: 'deploy', service: 'backend-api', state: 'running', startedAt: at(30) }],
    })

    const bar = rowOf(buildTimeline(run, NOW), 'leg-70').bars[0]!
    expect(bar.open).toBe(false)
    expect(bar.end).toBe(Date.parse(at(300)))
    expect(buildTimeline(run, NOW).end).toBe(Date.parse(at(300)))
  })
})

describe('percentOf', () => {
  it('clamps to 0 and 100', () => {
    const timeline: Timeline = { start: 1000, end: 2000, rows: [] }

    expect(percentOf(500, timeline)).toBe(0)
    expect(percentOf(1500, timeline)).toBe(50)
    expect(percentOf(3000, timeline)).toBe(100)
  })
})

describe('barText', () => {
  it('says label, times, duration and reason', () => {
    const bar: TimelineBar = {
      id: 'wait-0-run',
      kind: 'wait',
      waitKind: 'lock',
      start: Date.parse('2026-12-12T10:00:05Z'),
      end: Date.parse('2026-12-12T10:00:08Z'),
      open: false,
      label: 'Waiting: Lock',
      reason: 'waiting for run #41.',
    }

    expect(barText(bar)).toMatch(/^Waiting: Lock, \d{2}:\d{2}:\d{2} to \d{2}:\d{2}:\d{2} \(3s\)\. Waiting for run #41\.$/)
  })

  it('says now for an open bar', () => {
    const bar: TimelineBar = {
      id: 'queued-30',
      kind: 'queued',
      state: 'queued',
      start: Date.parse('2026-12-12T10:00:00Z'),
      end: Date.parse('2026-12-12T10:05:00Z'),
      open: true,
      label: 'Queued',
      reason: '',
    }

    expect(barText(bar)).toMatch(/^Queued, \d{2}:\d{2}:\d{2} to now \(5m 00s\)\.$/)
  })
})
