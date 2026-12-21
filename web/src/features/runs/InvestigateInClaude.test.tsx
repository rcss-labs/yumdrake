import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { adminMe, requests, runIds, server } from '../../test/server'
import { renderApp } from '../../test/render'
import { assistantStatusFixture } from '../../test/fixtures'
import { AssistantContext } from '../assistant/context'
import { RunActions } from './RunActions'
import { moveStoredRun, renderRun, storedRun } from './runTestUtils'

const handoff = (truncated: boolean) => ({
  headline: 'Run 105 of job roll-backends in dev-01 is failed',
  prompt: '# Investigate: the whole prompt',
  files: [{ name: 'run.md', content: '# Run' }],
  truncated,
})

describe('Investigate in Claude Code', () => {
  let written: string[]
  beforeEach(() => {
    written = []
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: {
        writeText: vi.fn((text: string) => {
          written.push(text)
          return Promise.resolve()
        }),
      },
    })
  })
  afterEach(() => vi.restoreAllMocks())

  const open = async () => {
    await userEvent.click(await screen.findByRole('button', { name: 'Investigate in Claude Code' }))
    return screen.findByRole('dialog', { name: 'Investigate in Claude Code' })
  }

  it.each([
    ['failed', runIds.partiallySucceeded, 'failed'],
    ['partially_succeeded', runIds.partiallySucceeded, 'partially_succeeded'],
    ['queued', runIds.running, 'queued'],
    ['waiting_approval', runIds.waitingApproval, 'waiting_approval'],
    ['running', runIds.running, 'running'],
    ['needs_reconciliation', runIds.needsReconciliation, 'needs_reconciliation'],
  ] as const)('is offered for a %s run', async (_name, id, state) => {
    moveStoredRun(id, state)
    renderRun(id, adminMe)
    expect(await screen.findByRole('button', { name: 'Investigate in Claude Code' })).toBeInTheDocument()
  })

  it.each([
    ['succeeded', runIds.succeeded, 'succeeded'],
    ['planned', runIds.planned, 'planned'],
    ['cancelled', runIds.partiallySucceeded, 'cancelled'],
  ] as const)('is not offered for a %s run', async (_name, id, state) => {
    moveStoredRun(id, state)
    renderRun(id, adminMe)
    await screen.findByTestId('run-lead')
    expect(screen.queryByRole('button', { name: 'Investigate in Claude Code' })).not.toBeInTheDocument()
  })

  it('offers the CLI command with an install hint, and copies it', async () => {
    moveStoredRun(runIds.partiallySucceeded, 'failed')
    renderRun(runIds.partiallySucceeded, adminMe)
    const popover = await open()
    expect(within(popover).getByText(`yumdrake investigate run ${runIds.partiallySucceeded}`)).toBeInTheDocument()
    expect(within(popover).getByRole('link', { name: /install the yumdrake cli/i })).toHaveAttribute('href', expect.stringContaining('cli/README.md'))
    await userEvent.click(within(popover).getByRole('button', { name: 'Copy command' }))
    expect(await within(popover).findByText('Copied')).toBeInTheDocument()
    expect(written).toEqual([`yumdrake investigate run ${runIds.partiallySucceeded}`])
    expect(requests.some((request) => request.path.endsWith('/handoff'))).toBe(false)
  })

  it('copies the full prompt the server builds', async () => {
    server.use(http.get('/api/v1/runs/:id/handoff', () => HttpResponse.json(handoff(false))))
    moveStoredRun(runIds.partiallySucceeded, 'failed')
    renderRun(runIds.partiallySucceeded, adminMe)
    const popover = await open()
    await userEvent.click(within(popover).getByRole('button', { name: 'Copy full prompt' }))
    await waitFor(() => expect(written).toEqual(['# Investigate: the whole prompt']))
    expect(await within(popover).findByText('Copied')).toBeInTheDocument()
    expect(within(popover).queryByText(/cut to fit/i)).not.toBeInTheDocument()
  })

  it('says when the prompt was cut to fit', async () => {
    server.use(http.get('/api/v1/runs/:id/handoff', () => HttpResponse.json(handoff(true))))
    moveStoredRun(runIds.partiallySucceeded, 'failed')
    renderRun(runIds.partiallySucceeded, adminMe)
    const popover = await open()
    await userEvent.click(within(popover).getByRole('button', { name: 'Copy full prompt' }))
    expect(await within(popover).findByText(/cut to fit/i)).toBeInTheDocument()
  })

  it('shows the server\'s reason when the prompt cannot be fetched', async () => {
    server.use(http.get('/api/v1/runs/:id/handoff', () => HttpResponse.json({ error: { code: 'forbidden', message: 'not allowed' } }, { status: 403 })))
    moveStoredRun(runIds.partiallySucceeded, 'failed')
    renderRun(runIds.partiallySucceeded, adminMe)
    const popover = await open()
    await userEvent.click(within(popover).getByRole('button', { name: 'Copy full prompt' }))
    expect(await within(popover).findByText(/not allowed/)).toBeInTheDocument()
    expect(written).toEqual([])
  })

  it('closes on Escape', async () => {
    moveStoredRun(runIds.partiallySucceeded, 'failed')
    renderRun(runIds.partiallySucceeded, adminMe)
    await open()
    await userEvent.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Investigate in Claude Code' })).not.toBeInTheDocument())
  })

  it('is hidden when an admin turned the claude_handoff feature off, and shown otherwise', async () => {
    moveStoredRun(runIds.partiallySucceeded, 'failed')
    const api = (featuresOff: string[]) => ({
      status: { ...assistantStatusFixture, features_off: featuresOff },
      visible: true,
      open: () => {},
      setPage: () => {},
      focus: null,
      setFocus: () => {},
    })
    const view = renderApp(
      <AssistantContext.Provider value={api(['claude_handoff'])}>
        <RunActions run={storedRun(runIds.partiallySucceeded)} reload={() => {}} />
      </AssistantContext.Provider>,
      { me: adminMe },
    )
    await waitFor(() => expect(screen.queryByText('Loading your session')).not.toBeInTheDocument())
    expect(screen.queryByRole('button', { name: 'Investigate in Claude Code' })).not.toBeInTheDocument()
    view.rerender(
      <AssistantContext.Provider value={api([])}>
        <RunActions run={storedRun(runIds.partiallySucceeded)} reload={() => {}} />
      </AssistantContext.Provider>,
    )
    expect(await screen.findByRole('button', { name: 'Investigate in Claude Code' })).toBeInTheDocument()
  })
})
