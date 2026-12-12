import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { chooseOption } from '../../test/select'
import { connectionsManagerMe, mockState, requests } from '../../test/server'

const route = '/admin/digests'

async function openSection() {
  renderApp(<App />, { route, me: connectionsManagerMe })
  await screen.findByRole('table', { name: 'Team digests' })
}

function rowOf(channel: string): HTMLElement {
  return screen.getByText(channel).closest('tr') as HTMLElement
}

async function openEditor(channel: string) {
  await userEvent.click(within(rowOf(channel)).getByRole('button', { name: `Edit digest of ${channel}` }))
  await screen.findByLabelText('Time')
}

describe('the weekly digests section', () => {
  it('lists each team with its schedule', async () => {
    await openSection()
    expect(rowOf('#payments')).toHaveTextContent('Mondays at 09:00, Europe/Berlin')
    expect(rowOf('#web')).toHaveTextContent('Not set')
  })

  it('saves a team\'s day, time and time zone', async () => {
    await openSection()
    await openEditor('#web')
    await chooseOption(userEvent, screen.getByRole('combobox', { name: 'Day' }), 'Friday')
    fireEvent.change(screen.getByLabelText('Time'), { target: { value: '16:30' } })
    await userEvent.clear(screen.getByLabelText('Time zone'))
    await userEvent.type(screen.getByLabelText('Time zone'), 'America/New_York')
    await userEvent.click(screen.getByLabelText('Send a weekly digest'))
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() =>
      expect(requests.find((request) => request.method === 'PUT' && request.path === '/api/v1/admin/digests/web')?.body).toEqual({
        enabled: true,
        weekday: 5,
        local_time: '16:30',
        timezone: 'America/New_York',
        use_assistant: false,
        webhook_url: '',
        webhook_secret: '',
      }),
    )
    await waitFor(() => expect(rowOf('#web')).toHaveTextContent('Fridays at 16:30, America/New_York'))
  })

  it('shows the error the server gives', async () => {
    await openSection()
    await openEditor('#web')
    fireEvent.change(screen.getByLabelText('Time'), { target: { value: '' } })
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('the time must be written HH:MM, for example 20:00')
  })

  it('disables the assistant choice when the assistant is off', async () => {
    mockState().digests.assistant_available = false
    await openSection()
    expect(screen.getByText('The assistant is off, so digests use the plain template.')).toBeInTheDocument()
    expect(within(rowOf('#payments')).getByText('Template')).toBeInTheDocument()
    expect(within(rowOf('#web')).getByText('Template')).toBeInTheDocument()
    await openEditor('#payments')
    expect(screen.getByLabelText('Write it with the assistant')).toBeDisabled()
    expect(screen.getByText('The assistant is off; the template is used.')).toBeInTheDocument()
  })

  it('stops a team\'s digests', async () => {
    await openSection()
    await openEditor('#payments')
    await userEvent.click(screen.getByRole('button', { name: 'Stop digests' }))
    await waitFor(() => expect(rowOf('#payments')).toHaveTextContent('Not set'))
    expect(requests.some((request) => request.method === 'DELETE' && request.path === '/api/v1/admin/digests/payments')).toBe(true)
  })

  it('shows why the template was used', async () => {
    const payments = mockState().digests.teams.find((team) => team.channel === '#payments')!
    payments.last_send = {
      due_at: '2026-12-07T08:00:00Z',
      state: 'queued',
      summary_by: 'template',
      fallback_reason: 'the data policy keeps prod data from OpenAI',
      finished_at: null,
    }
    await openSection()
    expect(await screen.findByText('the data policy keeps prod data from OpenAI')).toBeInTheDocument()
  })
})
