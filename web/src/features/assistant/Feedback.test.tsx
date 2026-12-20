import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderApp } from '../../test/render'
import { requests } from '../../test/server'
import { Feedback } from './Feedback'
import { S } from './strings'

const feedbackCalls = () => requests.filter((request) => request.method === 'PUT' && request.path === '/api/v1/assistant/requests/req-1/feedback')

afterEach(() => vi.restoreAllMocks())

describe('Feedback', () => {
  it('sends a rating, shows it as chosen and takes it back with a second press', async () => {
    renderApp(<Feedback requestId="req-1" text="An answer." detail="Sonnet 5.5 · 18,420 units · 12 s" />)
    const helpful = await screen.findByRole('button', { name: S.helpful })
    const notHelpful = screen.getByRole('button', { name: S.notHelpful })
    expect(helpful).toHaveAttribute('aria-pressed', 'false')

    await userEvent.click(helpful)
    await waitFor(() => expect(feedbackCalls()).toHaveLength(1))
    expect(feedbackCalls()[0]?.body).toEqual({ feedback: 1 })
    expect(helpful).toHaveAttribute('aria-pressed', 'true')

    await userEvent.click(notHelpful)
    await waitFor(() => expect(feedbackCalls()).toHaveLength(2))
    expect(feedbackCalls()[1]?.body).toEqual({ feedback: -1 })
    expect(helpful).toHaveAttribute('aria-pressed', 'false')
    expect(notHelpful).toHaveAttribute('aria-pressed', 'true')

    await userEvent.click(notHelpful)
    await waitFor(() => expect(feedbackCalls()).toHaveLength(3))
    expect(feedbackCalls()[2]?.body).toEqual({ feedback: null })
    expect(notHelpful).toHaveAttribute('aria-pressed', 'false')
  })

  it('copies the answer text', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
    renderApp(<Feedback requestId="req-1" text="An answer." detail="" />)
    await userEvent.click(await screen.findByRole('button', { name: S.copy }))
    expect(writeText).toHaveBeenCalledWith('An answer.')
    expect(await screen.findByText(S.copied)).toBeInTheDocument()
  })

  it('shows the model, units and time line', async () => {
    renderApp(<Feedback requestId="req-1" text="x" detail="Sonnet 5.5 · 18,420 units · 12 s" />)
    expect(await screen.findByText('Sonnet 5.5 · 18,420 units · 12 s')).toBeInTheDocument()
  })

  it('an answer without a request id can be copied but not rated', async () => {
    renderApp(<Feedback text="x" detail="" />)
    expect(await screen.findByRole('button', { name: S.copy })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: S.helpful })).not.toBeInTheDocument()
  })
})
