import { render as renderBare, screen, within } from '@testing-library/react'
import type { ReactElement } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import type { RunDetail } from '../../api/types'
import { mockState, runIds, runRow } from '../../test/server'
import { RunProgress } from './RunProgress'
import { RunsTable } from './RunsTable'
import { WhatFailed } from './WhatFailed'
import { serviceProgress, withWarnings } from './runModel'

const render = (ui: ReactElement) => renderBare(<MemoryRouter>{ui}</MemoryRouter>)

// Run 109 succeeded; its first step is made one that may fail, and it failed for one service.
function allowedRun(): RunDetail {
  const source = mockState().runs.find((candidate) => candidate.id === runIds.succeeded)
  if (!source) throw new Error('no run 109')
  const run: RunDetail = structuredClone(source)
  const step = run.steps.find((candidate) => candidate.use !== 'plan')!
  step.allow_failure = true
  const leg = run.legs.find((candidate) => candidate.kind === 'step' && candidate.step === step.name)!
  leg.state = 'failed'
  leg.allowed = true
  leg.failure_short = 'no such alias'
  run.summary = {
    ...run.summary,
    failures: [],
    allowed_failures: [{ leg_id: leg.id, service: leg.service, step: leg.step, kind: 'step', state: 'failed', short: 'no such alias', detail: '' }],
  }
  return run
}

describe('allow_failure on the run screens', () => {
  it('counts a service whose only failed leg was allowed as updated, and says the run has warnings', () => {
    const run = allowedRun()
    const leg = run.legs.find((candidate) => candidate.allowed)!
    const service = serviceProgress(run).find((candidate) => candidate.service === leg.service)!
    expect(service.status).toBe('succeeded')
    expect(service.updated).toBe(true)
    expect(withWarnings(run)).toBe(true)
    expect(withWarnings({ ...run, state: 'failed' })).toBe(false)
    expect(withWarnings(mockState().runs.find((candidate) => candidate.id === runIds.succeeded)!)).toBe(false)
  })

  it('writes "with warnings" beside the status of a succeeded run in the list, and only there', () => {
    const warned = runRow(allowedRun())
    const plain = runRow(mockState().runs.find((candidate) => candidate.id === runIds.restoreSucceeded)!)
    render(<RunsTable runs={[warned, plain]} showJob />)
    const warnedRow = screen.getByRole('link', { name: `#${warned.id}` }).closest('tr') as HTMLElement
    const plainRow = screen.getByRole('link', { name: `#${plain.id}` }).closest('tr') as HTMLElement
    expect(within(warnedRow).getByText('with warnings')).toBeInTheDocument()
    expect(within(plainRow).queryByText('with warnings')).not.toBeInTheDocument()
  })

  it('marks an allowed leg as failed (allowed), not as a plain failure', () => {
    const run = allowedRun()
    const leg = run.legs.find((candidate) => candidate.allowed)!
    render(<RunProgress run={run} scope={{ kind: 'step', step: leg.step }} onSelect={() => {}} />)
    const row = screen.getByRole('table', { name: `${leg.step} legs` }).querySelector(`tr[data-service="${leg.service}"]`) as HTMLElement
    expect(within(row).getByText('failed (allowed)')).toBeInTheDocument()
    expect(within(row).queryByText('Failed')).not.toBeInTheDocument()
  })

  it('lists an allowed failure under "Allowed to fail", not as what failed', () => {
    const run = allowedRun()
    render(<WhatFailed run={run} onShowLog={() => {}} />)
    expect(screen.getByRole('heading', { name: 'Allowed to fail' })).toBeInTheDocument()
    expect(screen.getByText(/was allowed to/)).toHaveTextContent('no such alias')
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
  })
})
