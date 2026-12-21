import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it, vi } from 'vitest'
import type { AssistantConversation } from '../../api/types'
import { renderApp } from '../../test/render'
import { requests, server } from '../../test/server'
import { AssistantPanel } from './AssistantPanel'
import { AssistantProvider } from './AssistantProvider'
import { useAssistant, useAssistantPage } from './context'
import { answerChat, frame, Opener, setStatus, simpleAnswer } from './assistantTestKit'
import { S } from './strings'

function RunPage() {
  useAssistantPage({ page: 'run', run_id: 4812 }, 'deploy-sysmonitor-lambda')
  return null
}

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
  it('shows the read-only line and the units used today with a meter', async () => {
    setStatus()
    await openPanel()
    const panel = screen.getByRole('complementary', { name: S.panelTitle })
    expect(within(panel).getByText(S.footer)).toBeInTheDocument()
    expect(within(panel).getByText('1,200 / 50,000 today')).toBeInTheDocument()
    const meter = within(panel).getByRole('meter', { name: S.unitsMeter })
    expect(meter).toHaveAttribute('aria-valuenow', '1200')
    expect(meter).toHaveAttribute('aria-valuemax', '50000')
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
    await userEvent.click(screen.getByText(S.suggestions.queue[0].label))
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
        frame('cite', { n: 1, handle: 'log:1', kind: 'log', quote: 'boom', run_id: 4812, leg_id: 3, seq: 9 }) +
        frame('card', { id: 'k1', kind: 'rerun_failed', run_id: 4812, params: {}, reason: 'Retry it' }) +
        frame('done', { reason: 'stop' }),
    )
    await openPanel({ task: 'explain_failure', context: { page: 'run', run_id: 4812 } })
    await userEvent.click(await screen.findByRole('button', { name: /not allowed/ }))
    expect(await screen.findByText(S.toolDenied)).toBeInTheDocument()
    expect((await screen.findAllByRole('button', { name: 'Citation 1' })).length).toBeGreaterThan(0)
    expect(await screen.findByText(S.reviewAndConfirm)).toBeInTheDocument()
  })

  it('a citation click sets the focus and goes to the run it belongs to', async () => {
    setStatus()
    answerChat(
      frame('text', { delta: 'See [1].' }) +
        frame('cite', { n: 1, handle: 'log:99:3:9', kind: 'log', quote: 'boom', run_id: 99, leg_id: 3, seq: 9 }) +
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
        frame('cite', { n: 1, handle: 'doc:turn on/it#enable-it', kind: 'doc', quote: 'q', guide: 'turn on/it', heading: 'Enable it' }) +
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

  it('the composer is disabled when the month is exhausted, and the notice names the day it resets', async () => {
    setStatus({ month_exhausted: true, month_resets_at: '2027-01-01T00:00:00+09:00' })
    await openPanel()
    expect(screen.getByRole('textbox', { name: S.inputLabel })).toBeDisabled()
    const notice = within(screen.getByRole('complementary', { name: S.panelTitle })).getByRole('status')
    expect(notice).toHaveTextContent(/monthly budget/i)
    expect(notice).toHaveTextContent('January 1')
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
    await userEvent.click(await screen.findByRole('button', { name: /Old question/ }))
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

  it('the stop button replaces send only while an answer streams', async () => {
    setStatus()
    server.use(
      http.post('/api/v1/assistant/chat', () => {
        const stream = new ReadableStream<Uint8Array>({
          start(controller) {
            controller.enqueue(new TextEncoder().encode(frame('tool', { name: 'get_run_log', args: '{"run_id":4812}', status: 'ok' })))
          },
        })
        return new HttpResponse(stream, { headers: { 'Content-Type': 'text/event-stream' } })
      }),
    )
    await openPanel({ task: 'ask', message: 'go', context: { page: 'other' } })
    expect(await screen.findByRole('button', { name: S.stop })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: S.send })).not.toBeInTheDocument()
    // The trace names the step in progress.
    expect(screen.getByRole('button', { name: 'Read the log of run #4812…' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: S.stop }))
    expect(screen.getByRole('button', { name: S.send })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: S.stop })).not.toBeInTheDocument()
  })
})

describe('when an admin turned off asking', () => {
  it('replaces the composer and suggestions with a note, and one-click features still answer', async () => {
    setStatus({ features_off: ['ask'] })
    const bodies = answerChat(simpleAnswer)
    await openPanel({ task: 'explain_failure', context: { page: 'run', run_id: 4812 } })
    await screen.findByText('Because the plan failed.')
    expect(bodies[0]?.task).toBe('explain_failure')
    expect(screen.queryByRole('textbox', { name: S.inputLabel })).not.toBeInTheDocument()
    expect(screen.getByText(S.askOff)).toBeInTheDocument()
  })

  it('keeps the one-click suggestions of the page and drops the ones that ask', async () => {
    setStatus({ features_off: ['ask'] })
    await openPanel({ task: 'ask', context: { page: 'run', run_id: 4812 } })
    for (const suggestion of S.suggestions.run) {
      const shown = screen.queryByText(suggestion.label)
      if (suggestion.task === 'ask') expect(shown).not.toBeInTheDocument()
      else expect(shown).toBeInTheDocument()
    }
    expect(screen.queryByRole('textbox', { name: S.inputLabel })).not.toBeInTheDocument()
    expect(screen.getByText(S.askOff)).toBeInTheDocument()
  })

  it('a 403 assistant_feature_off shows as a plain notice, not an alert', async () => {
    setStatus()
    server.use(
      http.post('/api/v1/assistant/chat', () =>
        HttpResponse.json({ error: { code: 'assistant_feature_off', message: 'x' } }, { status: 403 }),
      ),
    )
    await openPanel({ task: 'ask', context: { page: 'other' }, message: 'why?' })
    expect(await screen.findByText(S.featureOffNotice)).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })
})

describe('the start state', () => {
  const recent = (n: number) => ({ id: `c-${n}`, task: 'ask', title: `Question ${n}`, updated_at: new Date(Date.now() - n * 3_600_000).toISOString(), context: { page: 'run', run_id: n } })

  it('shows the page chip, the suggestions as cards with a note and three recent conversations', async () => {
    setStatus()
    server.use(http.get('/api/v1/assistant/conversations', () => HttpResponse.json({ conversations: [1, 2, 3, 4].map(recent) })))
    renderApp(
      <AssistantProvider>
        <RunPage />
        <Opener request={{ task: 'ask', context: { page: 'other' } }} />
        <AssistantPanel />
      </AssistantProvider>,
    )
    await userEvent.click(await screen.findByRole('button', { name: 'ask now' }))
    const panel = await screen.findByRole('complementary', { name: S.panelTitle })
    expect(within(panel).getByText(S.contextLooking)).toBeInTheDocument()
    expect(within(panel).getByText('Run #4812')).toBeInTheDocument()
    expect(within(panel).getByText('deploy-sysmonitor-lambda', { exact: false })).toBeInTheDocument()
    expect(within(panel).getByRole('heading', { name: S.startTitle.run })).toBeInTheDocument()
    for (const suggestion of S.suggestions.run) {
      const card = within(panel).getByText(suggestion.label).closest('button')
      expect(card).toHaveTextContent(suggestion.note)
    }
    await within(panel).findByText('Question 3')
    expect(within(panel).queryByText('Question 4')).not.toBeInTheDocument()
  })

  it('the context chip is not drawn on a page without a subject', async () => {
    setStatus()
    await openPanel()
    expect(screen.queryByText(S.contextLooking)).not.toBeInTheDocument()
  })
})

describe('the answer', () => {
  const answered =
    frame('meta', { conversation_id: 'c1', provider: 'bedrock', model: 'claude-sonnet-5-5', request_id: 'req-1' }) +
    frame('tool', { name: 'get_run', args: '{"run_id":4812}', status: 'ok' }) +
    frame('tool', { name: 'get_secret', args: '{"env":"preprod-eu"}', status: 'policy' }) +
    frame('text', { delta: 'The build step failed.' }) +
    frame('card', { id: 'k1', kind: 'rerun_failed', run_id: 4812, params: {}, reason: 'Retry it' }) +
    frame('usage', { in: 15000, out: 3420 }) +
    frame('done', { reason: 'complete' })

  it('keeps what it read behind a collapsed line, shows the hidden items when opened, and ends with rating, copy and the model line', async () => {
    setStatus()
    answerChat(answered)
    await openPanel({ task: 'explain_failure', context: { page: 'run', run_id: 4812 } })
    const trace = await screen.findByRole('button', { name: /Read 1 source · 1 hidden by policy/ })
    expect(trace).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByText(S.toolPolicy)).not.toBeInTheDocument()
    await userEvent.click(trace)
    expect(screen.getByText(S.toolPolicy)).toBeInTheDocument()

    expect(screen.getByText('The build step failed.')).toBeInTheDocument()
    expect(await screen.findByRole('button', { name: S.reviewAndConfirm })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: S.helpful })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: S.copy })).toBeInTheDocument()
    expect(screen.getByText(/^Sonnet 5\.5 · 18,420 units · \d+ s$|^Sonnet 5\.5 · 18,420 units$/)).toBeInTheDocument()
  })

  it('rates the answer by the request id of the stream', async () => {
    setStatus()
    answerChat(answered)
    await openPanel({ task: 'explain_failure', context: { page: 'run', run_id: 4812 } })
    await userEvent.click(await screen.findByRole('button', { name: S.helpful }))
    await waitFor(() =>
      expect(requests.some((request) => request.method === 'PUT' && request.path === '/api/v1/assistant/requests/req-1/feedback')).toBe(true),
    )
    expect(screen.getByRole('button', { name: S.helpful })).toHaveAttribute('aria-pressed', 'true')
  })

  it('copy puts the answer text on the clipboard', async () => {
    setStatus()
    answerChat(answered)
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
    await openPanel({ task: 'explain_failure', context: { page: 'run', run_id: 4812 } })
    await userEvent.click(await screen.findByRole('button', { name: S.copy }))
    expect(writeText).toHaveBeenCalledWith('The build step failed.')
  })

  it('shows the risk pill on the card only when the turn had a risk', async () => {
    setStatus()
    answerChat(answered.replace(frame('done', { reason: 'complete' }), frame('risk', { level: 'low', note: 'Safe to retry.' }) + frame('done', { reason: 'complete' })))
    await openPanel({ task: 'explain_failure', context: { page: 'run', run_id: 4812 } })
    const card = await screen.findByRole('region', { name: /Re-run the failed services/ })
    expect(within(card).getByText(S.riskLevel.low)).toBeInTheDocument()
  })

  it('draws no risk pill on a card from a turn without a risk', async () => {
    setStatus()
    answerChat(answered)
    await openPanel({ task: 'explain_failure', context: { page: 'run', run_id: 4812 } })
    const card = await screen.findByRole('region', { name: /Re-run the failed services/ })
    expect(within(card).queryByText(/risk/i)).not.toBeInTheDocument()
  })
})

describe('the history view', () => {
  it('opens from the head, lists every conversation with delete, and a row opens its conversation', async () => {
    setStatus()
    const rows = [1, 2, 3, 4, 5].map((n) => ({ id: `c-${n}`, task: 'ask', title: `Question ${n}`, updated_at: new Date(Date.now() - n * 3_600_000).toISOString(), context: { page: 'inventory' } }))
    const stored: AssistantConversation = {
      id: 'c-5',
      task: 'ask',
      title: 'Question 5',
      updated_at: rows[4]!.updated_at,
      context: { page: 'inventory' },
      messages: [
        { role: 'user', text: 'Which services?', tools: [], citations: [], cards: [] },
        { role: 'assistant', text: 'These ones.', tools: [], citations: [], cards: [] },
      ],
    }
    server.use(
      http.get('/api/v1/assistant/conversations', () => HttpResponse.json({ conversations: rows })),
      http.get('/api/v1/assistant/conversations/c-5', () => HttpResponse.json(stored)),
    )
    await openPanel()
    await userEvent.click(screen.getByRole('button', { name: S.historyLabel }))
    const panel = screen.getByRole('complementary', { name: S.panelTitle })
    expect(within(panel).getByRole('heading', { name: S.historyTitle })).toBeInTheDocument()
    expect(await within(panel).findAllByRole('button', { name: S.deleteConversation })).toHaveLength(5)
    expect(within(panel).queryByRole('heading', { name: S.startTitle.other })).not.toBeInTheDocument()
    await userEvent.click(within(panel).getByRole('button', { name: /Question 5/ }))
    expect(await screen.findByText('These ones.')).toBeInTheDocument()
    expect(within(panel).queryByRole('heading', { name: S.historyTitle })).not.toBeInTheDocument()
  })

  it('the new conversation button leaves the history for a fresh start', async () => {
    setStatus()
    await openPanel()
    await userEvent.click(screen.getByRole('button', { name: S.historyLabel }))
    await userEvent.click(screen.getByRole('button', { name: S.newConversation }))
    expect(screen.getByRole('heading', { name: S.startTitle.other })).toBeInTheDocument()
  })
})

describe('the limit', () => {
  it('with the allowance of the day used, the notice states the reset time, the composer is disabled and the meter is full', async () => {
    setStatus({ day_used: 50000, day_cap: 50000, day_resets_at: '2099-12-21T00:00:00+02:00' })
    await openPanel()
    const panel = screen.getByRole('complementary', { name: S.panelTitle })
    const notice = within(panel).getByRole('status')
    expect(notice).toHaveTextContent(S.limitDayTitle)
    expect(notice).toHaveTextContent(/resets at 00:00, in .+\./)
    expect(within(panel).getByRole('textbox', { name: S.inputLabel })).toBeDisabled()
    expect(within(panel).getByRole('meter', { name: S.unitsMeter })).toHaveAttribute('data-tone', 'bad')
    expect(within(panel).getByText('50,000 / 50,000 today')).toBeInTheDocument()
  })

  it('a conversation that is already open stays readable at the limit', async () => {
    setStatus({ day_used: 50000, day_cap: 50000, day_resets_at: '2099-12-21T00:00:00+02:00' })
    answerChat(simpleAnswer)
    await openPanel({ task: 'ask', message: 'go', context: { page: 'other' } })
    expect(await screen.findByText('Because the plan failed.')).toBeInTheDocument()
    expect(within(screen.getByRole('complementary', { name: S.panelTitle })).getByRole('status')).toHaveTextContent(S.limitDayTitle)
  })
})
