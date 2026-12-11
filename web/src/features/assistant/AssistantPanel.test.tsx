import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'
import type { AssistantConversation } from '../../api/types'
import { renderApp } from '../../test/render'
import { server } from '../../test/server'
import { AssistantPanel } from './AssistantPanel'
import { AssistantProvider } from './AssistantProvider'
import { useAssistant } from './context'
import { answerChat, frame, Opener, setStatus, simpleAnswer } from './assistantTestKit'
import { S } from './strings'

function FocusProbe() {
  const { focus } = useAssistant()
  return <output aria-label="focus">{focus ? focus.handle : 'none'}</output>
}

async function openPanel(context: React.ComponentProps<typeof Opener>['request'] = { task: 'ask', context: { page: 'other' } }) {
  const view = renderApp(
    <AssistantProvider>
      <Opener request={context} />
      <FocusProbe />
      <AssistantPanel />
    </AssistantProvider>,
  )
  await userEvent.click(await screen.findByRole('button', { name: 'ask now' }))
  await screen.findByRole('complementary', { name: S.panelTitle })
  return view
}

describe('the assistant panel', () => {
  it('shows provider, model and the read-only line', async () => {
    setStatus()
    await openPanel()
    const panel = screen.getByRole('complementary', { name: S.panelTitle })
    expect(within(panel).getByText(/bedrock/)).toHaveTextContent('haiku-fast')
    expect(within(panel).getByText(S.footer)).toBeInTheDocument()
    expect(within(panel).getByText(S.unitsToday(1200, 50000))).toHaveTextContent('1,200 of 50,000 units used today')
  })

  it('moves focus to the composer on opening', async () => {
    setStatus()
    await openPanel()
    expect(screen.getByRole('textbox', { name: S.inputLabel })).toHaveFocus()
  })

  it("shows the page's suggestions and sends one", async () => {
    setStatus()
    const bodies = answerChat(simpleAnswer)
    await openPanel({ task: 'ask', context: { page: 'queue' } })
    await userEvent.click(screen.getByRole('button', { name: S.suggestions.queue[0].label }))
    await waitFor(() => expect(bodies).toHaveLength(1))
    expect(bodies[0]).toMatchObject({ task: 'ask', message: S.suggestions.queue[0].label, context: { page: 'queue' } })
  })

  it('sends on Enter, adds a line on Shift+Enter and limits the text to 4000 characters', async () => {
    setStatus()
    const bodies = answerChat(simpleAnswer)
    await openPanel()
    const box = screen.getByRole('textbox', { name: S.inputLabel })
    expect(box).toHaveAttribute('maxlength', '4000')
    await userEvent.type(box, 'one{Shift>}{Enter}{/Shift}two')
    expect(box).toHaveValue('one\ntwo')
    await userEvent.type(box, '{Enter}')
    await waitFor(() => expect(bodies).toHaveLength(1))
    expect(bodies[0]?.message).toBe('one\ntwo')
    expect(box).toHaveValue('')
  })

  it('draws a card, a tool line with "not allowed" and a citation', async () => {
    setStatus()
    answerChat(
      frame('meta', { conversation_id: 'c1', provider: 'bedrock', model: 'haiku-fast' }) +
        frame('tool', { name: 'get_secret', args: 'db', status: 'denied' }) +
        frame('text', { delta: 'The step failed [1].' }) +
        frame('cite', { citation: { n: 1, handle: 'log:1', kind: 'log', quote: 'boom', run_id: 4812, leg_id: 3, seq: 9 } }) +
        frame('card', { card: { id: 'k1', kind: 'rerun_failed', run_id: 4812, params: {}, reason: 'Retry it' } }) +
        frame('done', { reason: 'stop' }),
    )
    await openPanel({ task: 'explain_failure', context: { page: 'run', run_id: 4812 } })
    expect(await screen.findByText(S.toolDenied)).toBeInTheDocument()
    expect((await screen.findAllByRole('button', { name: 'Citation 1' })).length).toBeGreaterThan(0)
    expect(await screen.findByText(S.reviewAndConfirm)).toBeInTheDocument()
  })

  it('a citation click sets the focus and goes to the run it belongs to', async () => {
    setStatus()
    answerChat(
      frame('text', { delta: 'See [1].' }) +
        frame('cite', { citation: { n: 1, handle: 'log:99:3:9', kind: 'log', quote: 'boom', run_id: 99, leg_id: 3, seq: 9 } }) +
        frame('done', { reason: 'stop' }),
    )
    const { location } = await openPanel({ task: 'explain_failure', context: { page: 'run', run_id: 4812 } })
    const [chip] = await screen.findAllByRole('button', { name: 'Citation 1' })
    await userEvent.click(chip as HTMLElement)
    expect(screen.getByLabelText('focus')).toHaveTextContent('log:99:3:9')
    expect(location().pathname).toBe('/runs/99')
  })

  it('a doc citation chip navigates inside the app, with the guide encoded, and keeps the conversation', async () => {
    setStatus()
    answerChat(
      frame('text', { delta: 'See the guide.' }) +
        frame('cite', { citation: { n: 1, handle: 'doc:turn on/it#enable-it', kind: 'doc', quote: 'q', guide: 'turn on/it', heading: 'Enable it' } }) +
        frame('done', { reason: 'stop' }),
    )
    const { location } = await openPanel({ task: 'explain_failure', context: { page: 'run', run_id: 4812 } })
    const chip = await screen.findByRole('link', { name: 'Citation 1' })
    expect(chip).toHaveAttribute('href', '/how-to/turn%20on%2Fit#enable-it')
    let defaultPrevented = false
    document.addEventListener('click', (event) => { defaultPrevented = event.defaultPrevented }, { once: true })
    await userEvent.click(chip)
    expect(defaultPrevented).toBe(true)
    expect(location().pathname).toBe('/how-to/turn%20on%2Fit')
    expect(location().hash).toBe('#enable-it')
    expect(screen.getByText('See the guide.')).toBeInTheDocument()
  })

  it('Escape closes and returns focus', async () => {
    setStatus()
    await openPanel()
    // The page's button is where focus was when the panel opened.
    expect(screen.getByRole('textbox', { name: S.inputLabel })).toHaveFocus()
    await userEvent.keyboard('{Escape}')
    expect(screen.queryByRole('complementary', { name: S.panelTitle })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'ask now' })).toHaveFocus()
  })

  it('closes with the close button', async () => {
    setStatus()
    await openPanel()
    await userEvent.click(screen.getByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('complementary', { name: S.panelTitle })).not.toBeInTheDocument()
  })

  it('the composer is disabled when the month is exhausted', async () => {
    setStatus({ month_exhausted: true })
    await openPanel()
    expect(screen.getByRole('textbox', { name: S.inputLabel })).toBeDisabled()
    expect(screen.getByText(/monthly budget/i)).toBeInTheDocument()
  })

  it('opening a stored conversation shows its turns', async () => {
    setStatus()
    const stored: AssistantConversation = {
      id: 'c-9',
      task: 'ask',
      title: 'Old question',
      updated_at: new Date().toISOString(),
      context: { page: 'other' },
      messages: [
        { role: 'user', text: 'What happened?', tools: [], citations: [], cards: [] },
        { role: 'assistant', text: 'Nothing much.', tools: [], citations: [], cards: [] },
      ],
    }
    server.use(
      http.get('/api/v1/assistant/conversations', () =>
        HttpResponse.json({ conversations: [{ id: 'c-9', task: 'ask', title: 'Old question', updated_at: stored.updated_at }] }),
      ),
      http.get('/api/v1/assistant/conversations/c-9', () => HttpResponse.json(stored)),
    )
    await openPanel()
    await userEvent.click(await screen.findByRole('button', { name: 'Old question' }))
    expect(await screen.findByText('What happened?')).toBeInTheDocument()
    expect(screen.getByText('Nothing much.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: S.newConversation }))
    expect(screen.queryByText('What happened?')).not.toBeInTheDocument()
  })

  it('shows a stop button while an answer is running', async () => {
    setStatus()
    server.use(
      http.post('/api/v1/assistant/chat', () => {
        const stream = new ReadableStream<Uint8Array>({
          start(controller) {
            controller.enqueue(new TextEncoder().encode(frame('text', { delta: 'partial' })))
          },
        })
        return new HttpResponse(stream, { headers: { 'Content-Type': 'text/event-stream' } })
      }),
    )
    await openPanel({ task: 'ask', message: 'go', context: { page: 'other' } })
    await userEvent.click(await screen.findByRole('button', { name: 'Stop' }))
    expect(screen.queryByRole('button', { name: 'Stop' })).not.toBeInTheDocument()
  })
})
