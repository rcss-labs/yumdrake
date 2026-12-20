import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it, vi } from 'vitest'
import type { AssistantConversationSummary } from '../../api/types'
import { renderApp } from '../../test/render'
import { server } from '../../test/server'
import { Conversations } from './Conversations'
import { S } from './strings'

const summary = (id: string, title: string, minutesAgo: number, context?: AssistantConversationSummary['context']): AssistantConversationSummary => ({
  id,
  task: 'ask',
  title,
  updated_at: new Date(Date.now() - minutesAgo * 60_000).toISOString(),
  context,
})
const newer = summary('c-2', 'Newer question', 0, { page: 'run', run_id: 4809 })
const older = summary('c-1', 'Older question', 3, { page: 'inventory' })

function serveList(list: AssistantConversationSummary[]) {
  server.use(http.get('/api/v1/assistant/conversations', () => HttpResponse.json({ conversations: list })))
}

describe('Conversations as the recent list of the start state', () => {
  it('lists the newest first as the API returns them, at most three', async () => {
    serveList([newer, older, summary('c-0', 'Third', 5), summary('c--1', 'Fourth', 9)])
    renderApp(<Conversations variant="recent" onOpen={vi.fn()} activeId={null} />)
    expect(await screen.findByRole('heading', { name: S.recent })).toBeInTheDocument()
    const items = await screen.findAllByRole('listitem')
    expect(items).toHaveLength(3)
    expect(items[0]).toHaveTextContent('Newer question')
    expect(items[1]).toHaveTextContent('Older question')
    expect(screen.queryByText('Fourth')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: S.deleteConversation })).not.toBeInTheDocument()
  })

  it('opens a conversation', async () => {
    serveList([older])
    const onOpen = vi.fn()
    renderApp(<Conversations variant="recent" onOpen={onOpen} activeId={null} />)
    await userEvent.click(await screen.findByRole('button', { name: /Older question/ }))
    expect(onOpen).toHaveBeenCalledWith('c-1')
  })

  it('draws nothing when there are none', async () => {
    let asked = false
    server.use(
      http.get('/api/v1/assistant/conversations', () => {
        asked = true
        return HttpResponse.json({ conversations: [] })
      }),
    )
    renderApp(<Conversations variant="recent" onOpen={vi.fn()} activeId={null} />)
    await waitFor(() => expect(asked).toBe(true))
    expect(screen.queryByRole('heading', { name: S.recent })).not.toBeInTheDocument()
    expect(screen.queryByRole('list')).not.toBeInTheDocument()
  })
})

describe('Conversations as the history view', () => {
  it('lists every conversation with where it was asked and when', async () => {
    serveList([newer, older, summary('c-0', 'Third', 5), summary('c--1', 'Fourth', 9)])
    renderApp(<Conversations variant="history" onOpen={vi.fn()} activeId={null} />)
    const items = await screen.findAllByRole('listitem')
    expect(items).toHaveLength(4)
    expect(items[0]).toHaveTextContent('Newer question')
    expect(items[0]).toHaveTextContent('Run #4809')
    expect(items[1]).toHaveTextContent('Inventory')
    expect(screen.getByText(S.historyNote)).toBeInTheDocument()
  })

  it('deletes and refetches', async () => {
    let conversations = [newer, older]
    const deleted: string[] = []
    server.use(
      http.get('/api/v1/assistant/conversations', () => HttpResponse.json({ conversations })),
      http.delete('/api/v1/assistant/conversations/:id', ({ params }) => {
        deleted.push(String(params.id))
        conversations = conversations.filter((conversation) => conversation.id !== params.id)
        return new HttpResponse(null, { status: 204 })
      }),
    )
    renderApp(<Conversations variant="history" onOpen={vi.fn()} activeId={null} />)
    const [firstDelete] = await screen.findAllByRole('button', { name: S.deleteConversation })
    await userEvent.click(firstDelete!)
    await waitFor(() => expect(screen.queryByText('Newer question')).not.toBeInTheDocument())
    expect(deleted).toEqual(['c-2'])
    expect(within(screen.getByRole('list')).getByText('Older question')).toBeInTheDocument()
  })

  it('says so when there is nothing yet', async () => {
    serveList([])
    renderApp(<Conversations variant="history" onOpen={vi.fn()} activeId={null} />)
    expect(await screen.findByText(S.historyEmpty)).toBeInTheDocument()
  })

  it('shows a placeholder while the list loads', async () => {
    server.use(http.get('/api/v1/assistant/conversations', async () => new Promise(() => {})))
    renderApp(<Conversations variant="history" onOpen={vi.fn()} activeId={null} />)
    expect(await screen.findByRole('status', { name: S.loadingHistory })).toBeInTheDocument()
  })
})
