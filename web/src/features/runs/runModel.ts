// What the run page works out from a run's legs: which services it changes, how far each has got, and what
// Run again, Restore and the strip need.
import type { LegState, RunDetail, RunLeg, Selection } from '../../api/types'
import type { StatusKey } from '../../ui'
import { phaseOf } from './phases'

// The legs of the steps the person asked for. The steps of the job's on_failure, on_success and always blocks are not part of how far the run has come.
const stepLegs = (run: RunDetail): RunLeg[] => {
  const afterwards = new Set(run.steps.filter((step) => phaseOf(step) !== 'run').map((step) => step.name))
  return run.legs.filter((leg) => leg.kind === 'step' && leg.service !== '' && !afterwards.has(leg.step))
}

// Only these actions leave something a restore can put back (config files, a task definition, a published
// site). A restart, a check, a shutdown or a resume does not; the inverse of a shutdown is a job that resumes.
// The server decides the same way from the operations the legs recorded (engine.LoadRestoreScopes).
// The restore-* uses are included because a restore run can itself be restored (the server records the undo as it does the first change).
const restorableUses = [
  'copy-config',
  'ecs-deploy',
  's3-publish',
  'restore-publish',
  'cf-origin',
  'restore-cf-origin',
  'route53-record',
  'restore-route53-record',
  'lambda-deploy',
  'restore-lambda',
]
const siteUses = ['s3-publish', 'restore-publish']

export interface ServiceProgress {
  service: string
  version: string
  /** The one status that stands for all of the service's step legs. */
  status: LegState
  /** Every step of the service succeeded. */
  updated: boolean
  /** A copy-config, ecs-deploy or s3-publish leg of the service succeeded, so a restore has something to undo. */
  changed: boolean
}

function overall(states: LegState[]): LegState {
  for (const worst of ['failed', 'unknown'] as const) if (states.includes(worst)) return worst
  for (const live of ['running', 'claimed', 'queued'] as const) if (states.includes(live)) return live
  if (states.length > 0 && states.every((state) => state === 'succeeded')) return 'succeeded'
  if (states.includes('cancelled')) return 'cancelled'
  if (states.includes('skipped')) return 'skipped'
  if (states.includes('succeeded')) return 'running'
  return 'pending'
}

/** One entry per service, in the order the run first mentions them. */
export function serviceProgress(run: RunDetail): ServiceProgress[] {
  const restorableSteps = new Set(run.steps.filter((step) => restorableUses.includes(step.use)).map((step) => step.name))
  const byService = new Map<string, RunLeg[]>()
  for (const leg of stepLegs(run)) byService.set(leg.service, [...(byService.get(leg.service) ?? []), leg])
  return Array.from(byService, ([service, legs]) => {
    // A leg that failed on a step that may fail did not fail its service.
    const states = legs.map((leg) => (leg.allowed ? 'succeeded' : leg.state))
    return {
      service,
      version: legs[0]?.version ?? '',
      status: overall(states),
      updated: states.every((state) => state === 'succeeded'),
      changed: legs.some((leg) => leg.state === 'succeeded' && restorableSteps.has(leg.step)),
    }
  })
}

/** A run that succeeded although legs of steps with allow_failure failed: shown as "with warnings" beside its status. */
export function withWarnings(run: { state: string; summary?: { allowed_failures?: unknown[] } }): boolean {
  return run.state === 'succeeded' && (run.summary?.allowed_failures?.length ?? 0) > 0
}

export const statusOfService = (progress: ServiceProgress): StatusKey => progress.status

export function updatedCount(run: RunDetail): number {
  return serviceProgress(run).filter((service) => service.updated).length
}

/** The services a restore would put back: the ones this run changed. */
export function changedServices(run: RunDetail): string[] {
  return serviceProgress(run)
    .filter((service) => service.changed)
    .map((service) => service.service)
}

/** Whether a restore of the run puts a published site back (some changed service ran an s3-publish step). */
export function restoresSite(run: RunDetail): boolean {
  const siteSteps = new Set(run.steps.filter((step) => siteUses.includes(step.use)).map((step) => step.name))
  return stepLegs(run).some((leg) => leg.state === 'succeeded' && siteSteps.has(leg.step))
}

/** The selection to plan again: the one the run was made with, or one rebuilt from its step legs (group, version, per-service versions). */
export function selectionToRepeat(run: RunDetail): Selection {
  if (run.selection && Object.keys(run.selection).length > 0) return run.selection
  const groupOfStep = new Map(run.steps.map((step) => [step.name, step.group]))
  const perGroup = new Map<string, Map<string, string>>()
  for (const leg of stepLegs(run)) {
    const group = groupOfStep.get(leg.step) ?? ''
    const services = perGroup.get(group) ?? new Map<string, string>()
    if (!services.has(leg.service)) services.set(leg.service, leg.version)
    perGroup.set(group, services)
  }
  const selection: Selection = {}
  for (const [group, services] of perGroup) {
    const versions = Array.from(services.values())
    selection[group] = { version: versions[0] ?? '', services: Object.fromEntries(services) }
  }
  return selection
}

export const plural = (count: number, singular: string, pluralForm = `${singular}s`) => `${count} ${count === 1 ? singular : pluralForm}`
