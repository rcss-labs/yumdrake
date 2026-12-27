import { act, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { Route, Routes } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { QueueView } from '../../api/types'
import { queueFixture } from '../../test/handlers'
import { renderApp } from '../../test/render'
import { failNext, server } from '../../test/server'
import { QueuePage } from './QueuePage'
import { AssistantContext } from '../assistant/context'

const path = '/api/v1/queue'

function show() {
  return renderApp(
    <Routes>
      <Route path="/queue" element={<QueuePage />} />
      <Route path="/runs/:id" element={<p>The run page</p>} />
    </Routes>,
    { route: '/queue' },
  )
}

function answer(change: (queue: QueueView) => void) {
  const queue = queueFixture()
  change(queue)
  server.use(http.get(path, () => HttpResponse.json(queue)))
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'], shouldAdvanceTime: true, now: new Date('2026-11-28T12:00:00Z') })
})
afterEach(() => {
  vi.useRealTimers()
})

describe('the queue page', () => {
  it('says how many runners there are and how many slots are busy', async () => {
    show()
    expect(await screen.findByText('2 runners, 5 of 16 slots busy')).toBeInTheDocument()
    expect(screen.getByText(/2 legs queued, oldest waiting 2m 0s/)).toBeInTheDocument()
  })

  it('uses the singular for one runner and says when nothing is queued', async () => {
    answer((queue) => {
      queue.runners = queue.runners.slice(0, 1)
      queue.queued_legs = 0
      queue.oldest_queued_at = null
    })
    show()
    expect(await screen.findByText('1 runner, 3 of 8 slots busy')).toBeInTheDocument()
    expect(screen.getByText('No legs queued')).toBeInTheDocument()
  })

  it('warns when no runner has reported, naming how long that takes to count', async () => {
    answer((queue) => {
      queue.runners = []
      queue.free_slots = 0
    })
    show()
    const warning = await screen.findByRole('alert')
    expect(warning).toHaveTextContent('No runner has reported for 2 minutes. Queued runs will not start until one does.')
    expect(screen.queryByText(/slots busy/)).not.toBeInTheDocument()
  })

  it('lists active and waiting runs with the reason and how long they have waited', async () => {
    show()
    const table = await screen.findByRole('table', { name: 'Active and waiting runs' })
    const waiting = within(table).getByRole('link', { name: '#42' }).closest('tr') as HTMLElement
    expect(within(waiting).getByText('Deploy backend')).toBeInTheDocument()
    expect(within(waiting).getByText('hetzner-01')).toBeInTheDocument()
    expect(within(waiting).getByText('Queued')).toBeInTheDocument()
    expect(within(waiting).getByText('2m 14s')).toBeInTheDocument()
  })

  it('sorts Waited by how long a run waited, longest first on the first click', async () => {
    answer((queue) => {
      // Run 41 entered the state later but has waited less in all; sorting by the time it started would put it first.
      queue.runs[0]!.waiting_since = '2026-11-28T11:59:00Z'
      queue.runs[0]!.waited_seconds = 10
      queue.runs[1]!.waiting_since = '2026-11-28T11:50:00Z'
      queue.runs[1]!.waited_seconds = 500
    })
    show()
    const table = await screen.findByRole('table', { name: 'Active and waiting runs' })
    const runs = () => within(table).getAllByRole('row').slice(1).map((row) => within(row).getAllByRole('cell')[0]?.textContent)
    await userEvent.click(within(table).getByRole('button', { name: 'Waited' }))
    expect(runs()).toEqual(['#42', '#41'])
    await userEvent.click(within(table).getByRole('button', { name: 'Waited' }))
    expect(runs()).toEqual(['#41', '#42'])
  })

  it('links a waiting reason to the run that blocks it', async () => {
    show()
    const table = await screen.findByRole('table', { name: 'Active and waiting runs' })
    const waiting = within(table).getByRole('link', { name: '#42' }).closest('tr') as HTMLElement
    expect(within(waiting).getByText(/Waiting for run/)).toBeInTheDocument()
    expect(within(waiting).getByRole('link', { name: '#41' })).toHaveAttribute('href', '/runs/41')
  })

  it('shows a reason that names no run as plain words', async () => {
    answer((queue) => {
      queue.runs[1]!.blocked_by_run_id = null
      queue.runs[1]!.wait_reason = 'waiting for a free runner'
    })
    show()
    expect(await screen.findByText('Waiting for a free runner')).toBeInTheDocument()
  })

  it('lists the locks with a shortened resource, the full one as a tooltip, and the holder', async () => {
    show()
    const table = await screen.findByRole('table', { name: 'Locks' })
    const full = 'ecs:111111111111:eu-west-1:cluster/main:service/billing-api'
    const resource = within(table).getByText(/^ecs:111111111111/)
    expect(resource).toHaveClass('mono')
    expect(resource).toHaveAttribute('title', full)
    expect(resource.textContent).toHaveLength(48)
    expect(resource.textContent).toContain('…')
    expect(within(table).getByRole('link', { name: '#41' })).toHaveAttribute('href', '/runs/41')
  })

  it('says so when there are no runs and no locks', async () => {
    answer((queue) => {
      queue.runs = []
      queue.locks = []
    })
    show()
    expect(await screen.findByText('No active or waiting runs')).toBeInTheDocument()
    expect(screen.getByText('No locks are held')).toBeInTheDocument()
  })

  it('filters the runs and the locks together by state, and sorts both from one menu', async () => {
    show()
    const bar = within(await screen.findByRole('group', { name: 'Filter and sort' }))
    expect(screen.getByRole('status')).toHaveTextContent('3 entries')
    await userEvent.click(bar.getByRole('button', { name: 'State' }))
    await userEvent.click(within(screen.getByRole('dialog', { name: 'State' })).getByRole('checkbox', { name: /Queued/ }))
    await userEvent.keyboard('{Escape}')
    expect(screen.getByRole('status')).toHaveTextContent('1 of 3 entries')
    expect(within(screen.getByRole('table', { name: 'Active and waiting runs' })).getByRole('link', { name: '#42' })).toBeInTheDocument()
    expect(screen.queryByRole('table', { name: 'Locks' })).not.toBeInTheDocument()
    expect(screen.getByText('No locks match the filters')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Reset' }))
    await userEvent.click(bar.getByRole('button', { name: /^Sort:/ }))
    await userEvent.click(screen.getByRole('radio', { name: 'Run' })) // highest first
    await userEvent.keyboard('{Escape}')
    const runs = within(screen.getByRole('table', { name: 'Active and waiting runs' })).getAllByRole('link').map((link) => link.textContent)
    expect(runs.filter((text) => text?.startsWith('#'))).toEqual(['#42', '#41', '#41']) // run 42, the run it waits for, then run 41
  })

  it('keeps the choices when the 5 second refresh brings new data', async () => {
    show()
    const bar = within(await screen.findByRole('group', { name: 'Filter and sort' }))
    await userEvent.click(bar.getByRole('button', { name: 'Environment' }))
    await userEvent.click(within(screen.getByRole('dialog', { name: 'Environment' })).getByRole('checkbox', { name: /hetzner-01/ }))
    await userEvent.keyboard('{Escape}')
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000)
    })
    expect(bar.getByRole('button', { name: 'Environment hetzner-01' })).toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent('3 entries')
  })

  it('refreshes every 5 seconds and keeps the last data with a note when a refresh fails', async () => {
    show()
    await screen.findByText('2 runners, 5 of 16 slots busy')
    failNext('GET', path, 500, 'internal', 'Broken')
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000)
    })
    expect(await screen.findByText(/Could not refresh\. Showing data from/)).toBeInTheDocument()
    expect(screen.getByText('2 runners, 5 of 16 slots busy')).toBeInTheDocument()
    // The next refresh works again and the note goes away.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000)
    })
    await vi.waitFor(() => expect(screen.queryByText(/Could not refresh/)).not.toBeInTheDocument())
  })
})

describe('the assistant page context', () => {
  it('reports its page to the assistant', async () => {
    const setPage = vi.fn()
    const assistant = { status: undefined, visible: false, open: vi.fn(), setPage, focus: null, setFocus: vi.fn() }
    renderApp(
      <AssistantContext.Provider value={assistant}>
        <QueuePage />
      </AssistantContext.Provider>,
    )
    await vi.waitFor(() => expect(setPage).toHaveBeenCalledWith({ page: 'queue' }))
  })
})
