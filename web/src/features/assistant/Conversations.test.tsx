import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it, vi } from 'vitest'
import type { AssistantConversationSummary } from '../../api/types'
import { renderApp } from '../../test/render'
import { server } from '../../test/server'
import { Conversations } from './Conversations'
import { S } from './strings'

const newer: AssistantConversationSummary = { id: 'c-2', task: 'ask', title: 'Newer question', updated_at: new Date().toISOString() }
const older: AssistantConversationSummary = { id: 'c-1', task: 'ask', title: 'Older question', updated_at: new Date(Date.now() - 3 * 60_000).toISOString() }

describe('Conversations', () => {
  it('lists the newest first as the API returns them', async () => {
    server.use(http.get('/api/v1/assistant/conversations', () => HttpResponse.json({ conversations: [newer, older] })))
    renderApp(<Conversations onOpen={vi.fn()} activeId={null} />)
    const items = await screen.findAllByRole('listitem')
    expect(items).toHaveLength(2)
    expect(items[0]).toHaveTextContent('Newer question')
    expect(items[1]).toHaveTextContent('Older question')
  })

  it('opens a conversation', async () => {
    server.use(http.get('/api/v1/assistant/conversations', () => HttpResponse.json({ conversations: [older] })))
    const onOpen = vi.fn()
    renderApp(<Conversations onOpen={onOpen} activeId={null} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Older question' }))
    expect(onOpen).toHaveBeenCalledWith('c-1')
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
    renderApp(<Conversations onOpen={vi.fn()} activeId={null} />)
    const [firstDelete] = await screen.findAllByRole('button', { name: S.deleteConversation })
    await userEvent.click(firstDelete!)
    await waitFor(() => expect(screen.queryByText('Newer question')).not.toBeInTheDocument())
    expect(deleted).toEqual(['c-2'])
    expect(within(screen.getByRole('list')).getByText('Older question')).toBeInTheDocument()
  })

  it('draws nothing when there are none', async () => {
    let asked = false
    server.use(
      http.get('/api/v1/assistant/conversations', () => {
        asked = true
        return HttpResponse.json({ conversations: [] })
      }),
    )
    renderApp(<Conversations onOpen={vi.fn()} activeId={null} />)
    await waitFor(() => expect(asked).toBe(true))
    expect(screen.queryByRole('heading', { name: S.recent })).not.toBeInTheDocument()
    expect(screen.queryByRole('list')).not.toBeInTheDocument()
  })
})
