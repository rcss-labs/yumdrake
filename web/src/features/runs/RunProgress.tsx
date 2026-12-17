// How a run is going, for any job shape. Three views of the same legs:
//   By step     the steps in run order, each with a strip of its service legs, and the chosen step's legs;
//   By service  one row per service with a segment per step, sized by how long it took;
//   Full log    the whole run's log.
// The chosen item is the console's scope (in the address), so the view follows the scope: the whole run is
// the full log, a service is By service, a step is By step, and one leg stays in the view it was chosen from.
// A run opens By step (RunPage picks defaultStep when the address names no scope).
import { Fragment, useMemo, useState, useSyncExternalStore } from 'react'
import { Link } from 'react-router-dom'
import type { LegState, RunDetail, RunLeg, RunStep } from '../../api/types'
import { isFinalRunState } from '../../api/types'
import { Segmented, statusLabel, statusShape, statusTone } from '../../ui'
import { servicePath } from '../service/servicePath'
import { needsAttention, planningStep } from './consoleModel'
import { phaseMark, phaseOf, type AfterPhase } from './phases'
import { wholeRun, type ConsoleScope } from './scope'
import { awaitsAction, rollbackNote, stageText } from './ecsRollout'
import { hasDetails, LegDetails, opensByItself } from './LegDetails'
import { clockOf, duration } from './time'
import './run-progress.css'

type View = 'step' | 'service' | 'log'

const viewOptions = [
  { value: 'step', label: 'By step' },
  { value: 'service', label: 'By service' },
  { value: 'log', label: 'Full log' },
]

// A clock for the running legs' "took so far", ticking every second while some leg is still at work.
const secondListeners = new Set<() => void>()
let secondTimer: ReturnType<typeof setInterval> | undefined
function subscribeSeconds(listener: () => void): () => void {
  secondListeners.add(listener)
  secondTimer ??= setInterval(() => secondListeners.forEach((notify) => notify()), 1000)
  return () => {
    secondListeners.delete(listener)
    if (secondListeners.size === 0 && secondTimer !== undefined) {
      clearInterval(secondTimer)
      secondTimer = undefined
    }
  }
}
const currentSecond = () => Math.floor(Date.now() / 1000) * 1000
const noSubscription = () => () => {}

/** Now, to the second; it only ticks while the run is not final (a final run's legs all have an end). */
export function useNow(ticking: boolean): number {
  return useSyncExternalStore(ticking ? subscribeSeconds : noSubscription, currentSecond)
}

const ms = (iso: string | null) => (iso ? new Date(iso).getTime() : Number.NaN)

/** Seconds the leg took, or has taken so far while it runs; null when it never started. */
function secondsOf(leg: RunLeg, now: number): number | null {
  const start = ms(leg.started_at)
  if (Number.isNaN(start)) return null
  const end = Number.isNaN(ms(leg.finished_at)) ? now : ms(leg.finished_at)
  return Math.max(0, Math.round((end - start) / 1000))
}

function clock(iso: string | null): string {
  const at = new Date(iso ?? '').getTime()
  return Number.isNaN(at) ? '' : clockOf(at)
}

const live = (state: LegState) => state === 'running' || state === 'claimed'

/** The one state that stands for several legs: trouble first, then work in progress, then done. */
function overall(states: LegState[]): LegState {
  for (const state of ['failed', 'unknown', 'running', 'claimed'] as const) if (states.includes(state)) return state
  if (states.length > 0 && states.every((state) => state === 'succeeded')) return 'succeeded'
  for (const state of ['queued', 'pending'] as const) if (states.includes(state)) return state
  if (states.includes('succeeded')) return 'succeeded'
  return states[0] ?? 'pending'
}

function Mark({ state }: { state: LegState }) {
  return (
    <span className="rp-mark" data-tone={statusTone(state)}>
      <span className="ui-shape" data-shape={statusShape(state)} aria-hidden="true" />
    </span>
  )
}

interface StepRow {
  /** The block of the job the step belongs to when it runs after the run's ordinary steps. */
  afterwards?: AfterPhase
  key: string // the step name, or ":resolve" / ":revalidate"
  label: string
  use: string
  group: string
  maxParallel: number
  /** How many tries the step may have in all; 0 without retry. */
  retryAttempts: number
  legs: RunLeg[]
  planning: boolean
  /** The step's own record; absent for the planning rows. */
  step?: RunStep
}

function buildRows(run: RunDetail): StepRow[] {
  const rows: StepRow[] = []
  for (const kind of ['resolve', 'revalidate'] as const) {
    const legs = run.legs.filter((leg) => leg.kind === kind)
    if (legs.length > 0) rows.push({ key: planningStep(kind), label: kind === 'resolve' ? 'Resolve' : 'Revalidate', use: 'plan', group: '', maxParallel: 0, retryAttempts: 0, legs, planning: true })
  }
  const steps: RunStep[] = [...run.steps].sort((a, b) => a.position - b.position)
  for (const step of steps) {
    rows.push({
      key: step.name,
      label: step.name,
      afterwards: phaseOf(step) === 'run' ? undefined : (phaseOf(step) as AfterPhase),
      use: step.use,
      group: step.group,
      maxParallel: step.max_parallel,
      retryAttempts: step.retry_attempts,
      legs: run.legs.filter((leg) => leg.kind === 'step' && leg.step === step.name && leg.service !== ''),
      planning: false,
      step,
    })
  }
  return rows
}

/** Which try a leg of a step that may be tried again is on: "try 2 of 3" while it waits or runs, "succeeded on try 2" once it passed after a retry. */
function tryNote(leg: RunLeg, attempts: number, now: number): string {
  if (attempts <= 0 || leg.try <= 1) return ''
  if (leg.state === 'succeeded') return `succeeded on try ${leg.try}`
  const note = `try ${leg.try} of ${attempts}`
  const wait = leg.state === 'pending' && leg.retry_at ? Math.ceil((ms(leg.retry_at) - now) / 1000) : 0
  if (!(wait > 0)) return note
  return `${note}, starts in ${wait < 60 ? `${wait}s` : `${Math.ceil(wait / 60)}m`}`
}

/** A step that rolls out in more than one batch; a step in one batch shows as it did before batches. */
function isBatched(row: StepRow): boolean {
  return (row.step?.batches ?? 0) > 1
}

/** A wait as the step states it: "2m", "90s", "1h". */
export function waitText(seconds: number): string {
  if (seconds > 0 && seconds % 3600 === 0) return `${seconds / 3600}h`
  if (seconds > 0 && seconds % 60 === 0) return `${seconds / 60}m`
  return `${seconds}s`
}

/** The batch part of a step's header: "in batches of 2, 2m between", or "in batches of 2" when there is no wait. */
function batchText(step: RunStep): string {
  const wait = step.batch_wait ?? 0
  return `in batches of ${step.batch_size}${wait > 0 ? `, ${waitText(wait)} between` : ''}`
}

const STOPPED_AT = /^not started: batch (\d+) of (\d+)/

/** Where a stopped step stopped: the first batch whose legs were skipped as not started, "stopped at batch 2 of 4". */
function stoppedAt(legs: RunLeg[]): string | null {
  let first: { batch: number; batches: string } | null = null
  for (const leg of legs) {
    const match = leg.state === 'skipped' ? STOPPED_AT.exec(leg.failure_short) : null
    if (match && (first === null || Number(match[1]) < first.batch)) first = { batch: Number(match[1]), batches: match[2]! }
  }
  return first === null ? null : `stopped at batch ${first.batch} of ${first.batches}`
}

/** While the next batch waits: "batch 2 of 4 starts in 1m 40s". Null when no batch is waiting to start. */
function nextBatchNote(row: StepRow, now: number): string | null {
  const next = row.step?.next_batch_at
  if (!next) return null
  const remaining = Math.ceil((ms(next) - now) / 1000)
  const pendingBatches = row.legs.filter((leg) => leg.state === 'pending').map((leg) => leg.batch ?? 0)
  if (!(remaining > 0) || pendingBatches.length === 0) return null
  return `batch ${Math.min(...pendingBatches)} of ${row.step?.batches} starts in ${duration(remaining)}`
}

/** Trouble first, then legs at work, then finished legs slowest first, then the ones that never ran. */
function legOrder(now: number) {
  const rank = (leg: RunLeg) => (needsAttention(leg.state) ? 0 : live(leg.state) ? 1 : leg.state === 'succeeded' ? 2 : 3)
  return (a: RunLeg, b: RunLeg) => rank(a) - rank(b) || (secondsOf(b, now) ?? -1) - (secondsOf(a, now) ?? -1)
}

function spanOf(legs: RunLeg[], now: number): string {
  const times = legs.map((leg) => secondsOf(leg, now)).filter((value): value is number => value !== null)
  if (times.length === 0) return ''
  const low = Math.min(...times)
  const high = Math.max(...times)
  return low === high ? duration(low) : `${duration(low)}–${duration(high)}`
}

/** The step a run opens on: the first one with a leg that needs attention, else the first step, else planning. */
export function defaultStep(run: RunDetail): string | undefined {
  const rows = buildRows(run)
  const stepRows = rows.filter((row) => !row.planning)
  return (stepRows.find((row) => row.legs.some((leg) => needsAttention(leg.state))) ?? stepRows[0] ?? rows[0])?.key
}

export function RunProgress({ run, scope, onSelect }: { run: RunDetail; scope: ConsoleScope; onSelect(scope: ConsoleScope): void }) {
  const now = useNow(!isFinalRunState(run.state))
  const rows = useMemo(() => buildRows(run), [run])
  const stepRows = rows.filter((row) => !row.planning)
  // A leg chosen from By service stays in By service; every other leg shows in By step.
  const [legView, setLegView] = useState<'step' | 'service'>('step')
  const viewOf: View = scope.kind === 'run' ? 'log' : scope.kind === 'service' ? 'service' : scope.kind === 'leg' ? legView : 'step'

  const services = useMemo(() => {
    const seen: string[] = []
    for (const row of stepRows) for (const leg of row.legs) if (!seen.includes(leg.service)) seen.push(leg.service)
    return seen
  }, [stepRows])

  const firstStep = defaultStep(run)
  const switchView = (next: string) => {
    if (next === 'log') onSelect(wholeRun)
    if (next === 'service' && services[0]) onSelect({ kind: 'service', service: services[0] })
    if (next === 'step' && firstStep) onSelect({ kind: 'step', step: firstStep })
  }

  // A step the run does not have (an old or mistyped address) falls back to the first step that needs attention.
  const named = scope.kind === 'step' || scope.kind === 'leg' ? scope.step : undefined
  const chosenStep = named !== undefined && rows.some((row) => row.key === named) ? named : firstStep
  const chooseLeg = (from: 'step' | 'service', step: string, service: string) => {
    setLegView(from)
    const same = scope.kind === 'leg' && scope.step === step && scope.service === service
    onSelect(same ? (from === 'step' ? { kind: 'step', step } : { kind: 'service', service }) : { kind: 'leg', step, service })
  }

  return (
    <section className="rp" aria-label="Progress">
      <div className="rp-head">
        <h2>Progress</h2>
        <div className="rp-legend" aria-hidden="true">
          <span data-tone="ok">done</span>
          <span data-tone="run">running</span>
          <span data-tone="bad">failed</span>
          <span data-tone="neutral">waiting or skipped</span>
        </div>
        <Segmented className="rp-views" label="Progress view" options={viewOptions} value={viewOf} onChange={switchView} />
      </div>

      {viewOf === 'step' && (
        <div className="rp-split">
          <div className="rp-steps" role="list" aria-label="Steps in run order">
            {rows.map((row, index) => {
              const state = overall(row.legs.map((leg) => leg.state))
              const done = row.legs.filter((leg) => leg.state === 'succeeded').length
              const first = index === 0 || rows[index - 1]?.planning !== row.planning
              return (
                <div key={row.key} role="listitem">
                  {first && <div className="rp-phase">{row.planning ? 'Before deploy' : 'Steps'}</div>}
                  <button
                    type="button"
                    className="rp-step"
                    data-step={row.key}
                    aria-current={chosenStep === row.key && scope.kind !== 'run' ? 'true' : undefined}
                    onClick={() => onSelect({ kind: 'step', step: row.key })}
                  >
                    <Mark state={state} />
                    <span className="rp-step-name">
                      <b>{row.label}</b>
                      {!row.planning && <span className="rp-use">{row.use}</span>}
                      {row.afterwards && <span className="rp-use">{phaseMark[row.afterwards]}</span>}
                      {!row.planning && (
                        <span className="rp-sub">
                          {row.group}
                          {row.legs.length > 0 && ` · ${done}/${row.legs.length}`}
                          {row.maxParallel > 0 && ` · ${row.maxParallel} at a time`}
                        </span>
                      )}
                    </span>
                    <span className="rp-span">{spanOf(row.legs, now)}</span>
                    <span className="rp-sr">{statusLabel(state)}</span>
                    {!row.planning && row.legs.length > 0 && (
                      <span className="rp-strip" aria-hidden="true">
                        {row.legs.map((leg) => (
                          <span key={leg.id} className="rp-sq" data-testid="leg-square" data-tone={statusTone(leg.state)} title={`${leg.service}: ${statusLabel(leg.state)}`} />
                        ))}
                      </span>
                    )}
                  </button>
                </div>
              )
            })}
          </div>
          <StepLegs run={run} row={rows.find((row) => row.key === chosenStep)} scope={scope} now={now} onLeg={(step, service) => chooseLeg('step', step, service)} />
        </div>
      )}

      {viewOf === 'service' && (
        <ByService
          run={run}
          stepRows={stepRows}
          services={services}
          scope={scope}
          now={now}
          onService={(service) => onSelect({ kind: 'service', service })}
          onLeg={(step, service) => chooseLeg('service', step, service)}
        />
      )}

      {viewOf === 'log' && <p className="rp-note">The whole run in order: planning, then every step and service as it happened. Filter lines or show errors only to narrow it.</p>}
    </section>
  )
}

function StepLegs({
  row,
  scope,
  now,
  onLeg,
}: {
  run: RunDetail
  row: StepRow | undefined
  scope: ConsoleScope
  now: number
  onLeg(step: string, service: string): void
}) {
  // The details the user opened or closed, by leg; every other leg with trouble opens by itself.
  const [toggled, setToggled] = useState<Record<number, boolean>>({})
  if (!row) return null
  if (row.planning || row.legs.length === 0) {
    return (
      <div className="rp-legs">
        <div className="rp-legs-h">
          <h3>{row.label}</h3>
        </div>
        <p className="rp-note">{row.planning ? 'Checks made before anything is deployed. Its log is below.' : 'This step has no service legs. Its log is below.'}</p>
      </div>
    )
  }
  const batched = isBatched(row)
  const byBatch = legOrder(now)
  const legs = [...row.legs].sort((a, b) => (batched ? (a.batch ?? 0) - (b.batch ?? 0) : 0) || byBatch(a, b))
  const wave = batched ? nextBatchNote(row, now) : null
  const stopped = batched ? stoppedAt(row.legs) : null
  const starts = legs.map((leg) => ms(leg.started_at)).filter((value) => !Number.isNaN(value))
  const ends = legs.map((leg) => (Number.isNaN(ms(leg.finished_at)) ? (Number.isNaN(ms(leg.started_at)) ? Number.NaN : now) : ms(leg.finished_at))).filter((value) => !Number.isNaN(value))
  const t0 = starts.length > 0 ? Math.min(...starts) : now
  const t1 = Math.max(t0 + 1000, ...ends)
  const finished = legs.filter((leg) => leg.state === 'succeeded')
  const slowest = finished.length > 1 ? finished.reduce((a, b) => ((secondsOf(a, now) ?? 0) >= (secondsOf(b, now) ?? 0) ? a : b)).id : null

  const isOpen = (leg: RunLeg) => toggled[leg.id] ?? opensByItself(leg)
  const detailed = legs.filter(hasDetails)
  const allOpen = detailed.every(isOpen)
  const toggleAll = () => setToggled({ ...toggled, ...Object.fromEntries(detailed.map((leg) => [leg.id, !allOpen])) })

  return (
    <div className="rp-legs">
      <div className="rp-legs-h">
        <h3>{row.label}</h3>
        <span className="rp-sub">{`${row.use} · ${row.group} · ${legs.length} ${legs.length === 1 ? 'service' : 'services'}`}</span>
        {batched && row.step && <span className="rp-sub">{batchText(row.step)}</span>}
        {stopped !== null && <span className="rp-sub">{stopped}</span>}
        {detailed.length > 1 && (
          <button type="button" className="rp-all" onClick={toggleAll}>
            {allOpen ? 'Collapse all' : 'Expand all'}
          </button>
        )}
      </div>
      {wave !== null && <p className="rp-note">{wave}</p>}
      <div className="rp-legs-scroll">
        <table aria-label={`${row.label} legs`}>
          <thead>
            <tr>
              <th>Service</th>
              <th className="rp-when">When</th>
              <th className="rp-num rp-started">Started</th>
              <th className="rp-num">Took</th>
            </tr>
          </thead>
          <tbody>
            {legs.map((leg, index) => {
              const seconds = secondsOf(leg, now)
              const start = ms(leg.started_at)
              const left = Number.isNaN(start) ? 0 : ((start - t0) / (t1 - t0)) * 100
              const width = seconds === null ? 0 : Math.max(1.5, ((seconds * 1000) / (t1 - t0)) * 100)
              const chosen = scope.kind === 'leg' && scope.step === row.key && scope.service === leg.service
              const open = hasDetails(leg) && isOpen(leg)
              const rollout = leg.ecs_rollout
              const stage = live(leg.state) && rollout?.stage ? stageText(rollout.stage) : ''
              return (
                <Fragment key={leg.id}>
                  {batched && leg.batch !== legs[index - 1]?.batch && (
                    <tr className="rp-grp">
                      <th colSpan={4} scope="colgroup">{`Batch ${leg.batch} of ${row.step?.batches}`}</th>
                    </tr>
                  )}
                  <tr data-service={leg.service} aria-current={chosen ? 'true' : undefined}>
                    <td>
                      <div className="rp-svc">
                        {hasDetails(leg) ? (
                          <button
                            type="button"
                            className="rp-toggle"
                            aria-expanded={open}
                            aria-label={`Details of ${leg.service}`}
                            onClick={() => setToggled({ ...toggled, [leg.id]: !open })}
                          >
                            <svg viewBox="0 0 24 24" aria-hidden="true">
                              <path d="m9 6 6 6-6 6" />
                            </svg>
                          </button>
                        ) : (
                          <span className="rp-toggle" aria-hidden="true" />
                        )}
                        <Mark state={leg.state} />
                        <button type="button" className="rp-link" aria-label={`Show the log of ${leg.service} in ${row.key}`} onClick={() => onLeg(row.key, leg.service)}>
                          {leg.service}
                        </button>
                        {leg.allowed ? (
                          <span className="rp-tag rp-tag-warn">failed (allowed)</span>
                        ) : needsAttention(leg.state) ? (
                          <span className="rp-tag rp-tag-bad">{statusLabel(leg.state)}</span>
                        ) : (
                          <span className="rp-sr">{statusLabel(leg.state)}</span>
                        )}
                        {rollout && rollbackNote(rollout) !== '' && <span className="rp-tag rp-tag-bad">{rollbackNote(rollout)}</span>}
                        {rollout && awaitsAction(rollout) && <span className="rp-tag rp-tag-warn">needs action</span>}
                        {stage !== '' && <span className="rp-sub">{stage}</span>}
                        {leg.id === slowest && <span className="rp-tag rp-tag-slow">slowest</span>}
                        {leg.attempt > 1 && <span className="rp-sub">attempt {leg.attempt}</span>}
                        {tryNote(leg, row.retryAttempts, now) !== '' && <span className="rp-sub">{tryNote(leg, row.retryAttempts, now)}</span>}
                        {batched && leg.state === 'skipped' && leg.failure_short !== '' && <span className="rp-sub">{leg.failure_short}</span>}
                        <Link className="rp-page" to={servicePath(leg.service)} aria-label={`${leg.service} service page`}>
                          Page
                        </Link>
                      </div>
                    </td>
                    <td className="rp-when">
                      <span className="rp-bar">
                        {seconds !== null && <span data-tone={statusTone(leg.state)} style={{ left: `${left}%`, width: `${Math.min(width, 100 - left)}%` }} />}
                      </span>
                    </td>
                    <td className="rp-num rp-started">{clock(leg.started_at)}</td>
                    <td className="rp-num">{seconds === null ? statusLabel(leg.state) : `${duration(seconds)}${live(leg.state) ? '…' : ''}`}</td>
                  </tr>
                  {open && (
                    <tr className="rp-more">
                      <td colSpan={4}>
                        <LegDetails leg={leg} />
                      </td>
                    </tr>
                  )}
                </Fragment>
              )
            })}
          </tbody>
        </table>
      </div>
    </div>
  )
}

function ByService({
  stepRows,
  services,
  scope,
  now,
  onService,
  onLeg,
}: {
  run: RunDetail
  stepRows: StepRow[]
  services: string[]
  scope: ConsoleScope
  now: number
  onService(service: string): void
  onLeg(step: string, service: string): void
}) {
  // Services are listed under the group of the first step they take part in, groups in run order.
  const groups: { group: string; steps: StepRow[]; services: string[] }[] = []
  for (const service of services) {
    const first = stepRows.find((row) => row.legs.some((leg) => leg.service === service))
    const group = first?.group ?? ''
    let entry = groups.find((candidate) => candidate.group === group)
    if (!entry) {
      entry = { group, steps: stepRows.filter((row) => row.group === group), services: [] }
      groups.push(entry)
    }
    entry.services.push(service)
  }

  return (
    <div className="rp-bysvc">
      <table aria-label="Services">
        <tbody>
          {groups.map((entry) => [
            <tr key={`g-${entry.group}`} className="rp-grp">
              <th colSpan={3} scope="colgroup">
                {entry.group}
                <span className="rp-sub">{` · ${entry.steps.map((row) => row.label).join(' → ')}`}</span>
              </th>
            </tr>,
            ...entry.services.map((service) => {
              const parts = stepRows
                .map((row) => ({ row, leg: row.legs.find((leg) => leg.service === service) }))
                .filter((part): part is { row: StepRow; leg: RunLeg } => part.leg !== undefined)
              const total = parts.reduce((sum, part) => sum + (secondsOf(part.leg, now) ?? 0), 0)
              const chosen = scope.kind === 'service' && scope.service === service
              return (
                <tr key={service} className="rp-srow" aria-current={chosen ? 'true' : undefined}>
                  <th scope="row">
                    <button type="button" className="rp-link" onClick={() => onService(service)}>
                      {service}
                    </button>
                  </th>
                  <td className="rp-segs">
                    {parts.map(({ row, leg }) => {
                      const seconds = secondsOf(leg, now)
                      const isChosen = scope.kind === 'leg' && scope.step === row.key && scope.service === service
                      return (
                        <button
                          key={leg.id}
                          type="button"
                          className="rp-seg"
                          data-tone={statusTone(leg.state)}
                          aria-current={isChosen ? 'true' : undefined}
                          style={{ flexGrow: Math.max(4, seconds ?? 4) }}
                          aria-label={`${service} in ${row.key}: ${leg.allowed ? 'failed (allowed)' : statusLabel(leg.state)}${seconds === null ? '' : `, ${duration(seconds)}`}`}
                          title={`${row.key}: ${statusLabel(leg.state)}${seconds === null ? '' : `, ${duration(seconds)}`}`}
                          onClick={() => onLeg(row.key, service)}
                        />
                      )
                    })}
                  </td>
                  <td className="rp-num">{duration(total)}</td>
                </tr>
              )
            }),
          ])}
        </tbody>
      </table>
    </div>
  )
}
