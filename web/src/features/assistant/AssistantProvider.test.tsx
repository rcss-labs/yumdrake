import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { requests } from '../../test/server'
import { AssistantPanel } from './AssistantPanel'
import { AssistantProvider } from './AssistantProvider'
import { useAssistantPage } from './context'
import { answerChat, Opener, setStatus, simpleAnswer } from './assistantTestKit'
import { S } from './strings'

function RunPage() {
  useAssistantPage({ page: 'run', run_id: 4812, job_id: 7, environment: 'prod' })
  return null
}

function renderProvider(ui: React.ReactElement) {
  return renderApp(
    <AssistantProvider>
      {ui}
      <AssistantPanel />
    </AssistantProvider>,
  )
}

describe('the assistant provider', () => {
  it('renders nothing when status says unavailable', async () => {
    renderApp(<App />)
    await screen.findByRole('navigation', { name: 'Main' })
    await waitFor(() => expect(requests.some((request) => request.path === '/api/v1/assistant/status')).toBe(true))
    expect(screen.queryByRole('complementary')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: new RegExp(S.ask) })).not.toBeInTheDocument()
    expect(requests.filter((request) => request.path.startsWith('/api/v1/assistant/') && request.path !== '/api/v1/assistant/status')).toEqual([])
  })

  it('renders nothing when the person may not use it', async () => {
    setStatus({ may_use: false })
    renderApp(<App />)
    await screen.findByRole('navigation', { name: 'Main' })
    await waitFor(() => expect(requests.some((request) => request.path === '/api/v1/assistant/status')).toBe(true))
    expect(screen.queryByRole('button', { name: new RegExp(S.ask) })).not.toBeInTheDocument()
    expect(screen.queryByRole('complementary')).not.toBeInTheDocument()
  })

  it('open with explain_failure starts a turn with the run in the context', async () => {
    setStatus()
    const bodies = answerChat(simpleAnswer)
    renderProvider(<Opener request={{ task: 'explain_failure', context: { page: 'run', run_id: 4812, job_id: 7, environment: 'prod' } }} />)
    await userEvent.click(await screen.findByRole('button', { name: 'ask now' }))
    expect(await screen.findByRole('complementary', { name: S.panelTitle })).toBeInTheDocument()
    await waitFor(() => expect(bodies).toHaveLength(1))
    expect(bodies[0]).toMatchObject({
      task: 'explain_failure',
      message: S.openingMessage.explain_failure,
      context: { page: 'run', run_id: 4812 },
    })
    expect(await screen.findByText('Because the plan failed.')).toBeInTheDocument()
  })

  it('a request from page other takes the page context the provider holds', async () => {
    setStatus()
    const bodies = answerChat(simpleAnswer)
    renderProvider(
      <>
        <RunPage />
        <Opener request={{ task: 'ask', message: 'hello', context: { page: 'other' } }} />
      </>,
    )
    await userEvent.click(await screen.findByRole('button', { name: 'ask now' }))
    await waitFor(() => expect(bodies).toHaveLength(1))
    expect(bodies[0]?.context).toMatchObject({ page: 'run', run_id: 4812, job_id: 7, environment: 'prod' })
    expect(bodies[0]?.message).toBe('hello')
  })

  it('a task on another run starts a new conversation', async () => {
    setStatus()
    const bodies = answerChat(simpleAnswer)
    renderProvider(
      <>
        <Opener label="first" request={{ task: 'explain_failure', context: { page: 'run', run_id: 1 } }} />
        <Opener label="second" request={{ task: 'explain_failure', context: { page: 'run', run_id: 2 } }} />
      </>,
    )
    await userEvent.click(await screen.findByRole('button', { name: 'first' }))
    await screen.findByText('Because the plan failed.')
    await userEvent.click(screen.getByRole('button', { name: 'second' }))
    await waitFor(() => expect(bodies).toHaveLength(2))
    expect(bodies[1]?.conversation_id).toBeUndefined()
    await waitFor(() => expect(screen.getAllByText(S.openingMessage.explain_failure)).toHaveLength(1))
  })
})
