// Which part of a run the console shows. It lives in the address (?step=name, ?service=name, both for one
// leg; ?view=log for the whole run) so a link to a failed service opens on its log. An address that names
// none of them leaves the choice to the page, which opens By step.
import { useCallback } from 'react'
import { useSearchParams } from 'react-router-dom'

export type ConsoleScope =
  | { kind: 'run' }
  | { kind: 'step'; step: string }
  | { kind: 'service'; service: string }
  /** One leg: one service in one step. */
  | { kind: 'leg'; step: string; service: string }

export const wholeRun: ConsoleScope = { kind: 'run' }

/** The scope an address stands for; a step and a service together are that one leg. */
export function scopeFromSearch(params: URLSearchParams): ConsoleScope {
  const step = params.get('step')
  const service = params.get('service')
  if (step && service) return { kind: 'leg', step, service }
  if (step) return { kind: 'step', step }
  if (service) return { kind: 'service', service }
  return wholeRun
}

export function sameScope(a: ConsoleScope, b: ConsoleScope): boolean {
  if (a.kind !== b.kind) return false
  if (a.kind === 'step' && b.kind === 'step') return a.step === b.step
  if (a.kind === 'service' && b.kind === 'service') return a.service === b.service
  if (a.kind === 'leg' && b.kind === 'leg') return a.step === b.step && a.service === b.service
  return true
}

/** Whether the address names a scope; without one, scopeFromSearch answers the whole run. */
export function scopeChosen(params: URLSearchParams): boolean {
  return params.has('step') || params.has('service') || params.get('view') === 'log'
}

/**
 * The scope in the address, a setter that replaces the history entry (other parameters are kept), and
 * whether the address names a scope at all.
 */
export function useConsoleScope(): [ConsoleScope, (scope: ConsoleScope) => void, boolean] {
  const [params, setParams] = useSearchParams()
  const scope = scopeFromSearch(params)
  const chosen = scopeChosen(params)
  const setScope = useCallback(
    (next: ConsoleScope) => {
      setParams(
        (current) => {
          const updated = new URLSearchParams(current)
          updated.delete('step')
          updated.delete('service')
          updated.delete('view')
          if (next.kind === 'run') updated.set('view', 'log')
          if (next.kind === 'step' || next.kind === 'leg') updated.set('step', next.step)
          if (next.kind === 'service' || next.kind === 'leg') updated.set('service', next.service)
          return updated
        },
        { replace: true },
      )
    },
    [setParams],
  )
  return [scope, setScope, chosen]
}
