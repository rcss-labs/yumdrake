import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { beforeEach, describe, expect, it } from 'vitest'
import { App } from '../../App'
import { changeWindowsKey } from './changeWindowsQueries'
import type { ChangeWindow, ChangeWindowRequest } from '../../api/types'
import { renderApp } from '../../test/render'
import { chooseOption, selectedValue } from '../../test/select'
import { adminMe, delayNext, mockState, server } from '../../test/server'

const route = '/admin/change-windows'
const listPath = '/api/v1/change-windows'
const adminPath = '/api/v1/admin/change-windows'
const settingsPath = '/api/v1/settings/general'
const inventoryPath = '/api/v1/inventory'
const invalidMessage = 'start must be before end'
const instanceZone = 'Europe/Berlin'
const firstEnvironment = 'hetzner-01'

interface Sent {
  method: string
  path: string
  body?: unknown
}

/** Every write the section sent, in order. The handlers below answer from these windows. */
const sent: Sent[] = []
let windows: ChangeWindow[] = []
let nextFailure: string | null = null

function windowFixture(overrides: Partial<ChangeWindow> & Pick<ChangeWindow, 'id' | 'name'>): ChangeWindow {
  return {
    environment: 'prod-01',
    label: '',
    weekdays: [1, 2, 3, 4, 5],
    start: '09:00',
    end: '16:00',
    timezone: 'Europe/Berlin',
    enabled: true,
    description: 'Mon-Fri 09:00-16:00 Europe/Berlin',
    open_now: false,
    next_opens_at: null,
    created_by_name: 'Dana Levi',
    created_at: '2026-12-01T10:00:00Z',
    updated_at: '2026-12-01T10:00:00Z',
    ...overrides,
  }
}

function rowOf(name: string) {
  return screen.getByRole('row', { name: new RegExp(name) })
}

async function openSection() {
  const rendered = renderApp(<App />, { route, me: adminMe })
  await screen.findByRole('heading', { name: 'Change windows' })
  await waitFor(() => expect(rendered.queryClient.getQueryState(changeWindowsKey)?.status).toBe('success'))
  return rendered
}

async function openNewForm() {
  await userEvent.click(screen.getByRole('button', { name: 'New change window' }))
  return screen.findByRole('heading', { name: 'New change window' })
}

describe('the Change windows section', () => {
  beforeEach(() => {
    sent.length = 0
    nextFailure = null
    windows = []
    mockState().general.default_timezone = instanceZone
    server.use(
      http.get(listPath, () => HttpResponse.json({ windows })),
      http.post(adminPath, async ({ request }) => {
        const body = (await request.json()) as ChangeWindowRequest
        sent.push({ method: 'POST', path: adminPath, body })
        if (nextFailure) {
          const message = nextFailure
          nextFailure = null
          return HttpResponse.json({ error: { code: 'invalid', message } }, { status: 400 })
        }
        const created = windowFixture({ id: 9, ...body })
        windows = [...windows, created]
        return HttpResponse.json(created, { status: 201 })
      }),
      http.put(`${adminPath}/:id`, async ({ request, params }) => {
        const body = (await request.json()) as ChangeWindowRequest
        const path = `${adminPath}/${params.id}`
        sent.push({ method: 'PUT', path, body })
        if (nextFailure) {
          const message = nextFailure
          nextFailure = null
          return HttpResponse.json({ error: { code: 'invalid', message } }, { status: 400 })
        }
        const updated = windowFixture({
          ...windows.find((window) => window.id === Number(params.id))!,
          ...body,
          id: Number(params.id),
        })
        windows = windows.map((window) => (window.id === updated.id ? updated : window))
        return HttpResponse.json(updated)
      }),
      http.delete(`${adminPath}/:id`, ({ request, params }) => {
        sent.push({ method: 'DELETE', path: new URL(request.url).pathname })
        windows = windows.filter((window) => window.id !== Number(params.id))
        return new HttpResponse(null, { status: 204 })
      }),
    )
  })

  it('lists each window with what it applies to, when it runs and its state', async () => {
    windows = [
      windowFixture({ id: 1, name: 'Weekday prod window', open_now: true }),
      windowFixture({
        id: 2,
        name: 'Production label window',
        environment: '',
        label: 'production',
        enabled: false,
        description: 'Mon-Fri 09:00-17:00 UTC',
        timezone: 'UTC',
      }),
      windowFixture({
        id: 3,
        name: 'Preprod window',
        environment: 'preprod-01',
        next_opens_at: '2026-12-14T07:00:00Z',
        description: 'Sun-Thu 09:00-16:00 Europe/Berlin',
      }),
    ]
    await openSection()
    const open = rowOf('Weekday prod window')
    expect(within(open).getByText('environment prod-01')).toBeInTheDocument()
    expect(within(open).getByText('Mon-Fri 09:00-16:00 Europe/Berlin')).toBeInTheDocument()
    expect(within(open).getByText('Open now')).toBeInTheDocument()
    const disabled = rowOf('Production label window')
    expect(within(disabled).getByText('label production')).toBeInTheDocument()
    expect(within(disabled).getByText('Disabled')).toBeInTheDocument()
    expect(within(rowOf('Preprod window')).getByText(/^Opens /)).toBeInTheDocument()
    expect(screen.getByText(/Runs in these environments start only while a window is open/)).toBeInTheDocument()
  })

  it('filters by state and sorts by a column header', async () => {
    windows = [
      windowFixture({ id: 1, name: 'Weekday prod window', open_now: true }),
      windowFixture({ id: 2, name: 'Alpha window', enabled: false }),
    ]
    const user = userEvent.setup()
    await openSection()
    const windowNames = () => screen.getAllByRole('row').slice(1).map((row) => within(row).getAllByRole('cell')[0]?.textContent)
    expect(windowNames()).toEqual(['Alpha window', 'Weekday prod window'])
    await user.click(within(screen.getByRole('group', { name: 'Filter and sort' })).getByRole('button', { name: 'State' }))
    await user.click(within(screen.getByRole('dialog', { name: 'State' })).getByRole('checkbox', { name: /^Open now/ }))
    expect(windowNames()).toEqual(['Weekday prod window'])
    await user.keyboard('{Escape}')
    await user.click(screen.getByRole('button', { name: 'Reset' }))
    await user.click(screen.getByRole('button', { name: 'Name' }))
    expect(windowNames()).toEqual(['Weekday prod window', 'Alpha window'])
  })

  it('says so when there are no windows', async () => {
    windows = []
    await openSection()
    expect(screen.getByText('No change windows. Runs start whenever they are queued.')).toBeInTheDocument()
  })

  it('creates a window with the form values and closes the form', async () => {
    windows = []
    await openSection()
    await openNewForm()
    await userEvent.type(screen.getByLabelText('Name'), 'Tue-Thu daytime')
    await chooseOption(userEvent, screen.getByLabelText('Environment name'), 'prod-01')
    await userEvent.clear(screen.getByLabelText('End'))
    await userEvent.type(screen.getByLabelText('End'), '16:00')
    await userEvent.click(screen.getByRole('checkbox', { name: 'Mon' }))
    await userEvent.click(screen.getByRole('checkbox', { name: 'Fri' }))
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(screen.queryByRole('heading', { name: 'New change window' })).not.toBeInTheDocument())
    expect(sent).toEqual([
      {
        method: 'POST',
        path: adminPath,
        body: {
          name: 'Tue-Thu daytime',
          environment: 'prod-01',
          label: '',
          weekdays: [2, 3, 4],
          start: '09:00',
          end: '16:00',
          timezone: instanceZone,
          enabled: true,
        },
      },
    ])
    expect(await screen.findByRole('row', { name: /Tue-Thu daytime/ })).toBeInTheDocument()
  })

  it('edits a window with PUT to its own address', async () => {
    windows = [windowFixture({ id: 1, name: 'Weekday prod window' })]
    await openSection()
    await userEvent.click(
      within(rowOf('Weekday prod window')).getByRole('button', {
        name: 'Edit Weekday prod window',
      }),
    )
    const name = screen.getByLabelText('Name')
    expect(name).toHaveValue('Weekday prod window')
    expect(selectedValue(screen.getByLabelText('Environment name'))).toBe('prod-01')
    await userEvent.clear(name)
    await userEvent.type(name, 'Weekday prod, renamed')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(sent).toHaveLength(1))
    expect(sent[0]).toEqual({
      method: 'PUT',
      path: `${adminPath}/1`,
      body: {
        name: 'Weekday prod, renamed',
        environment: 'prod-01',
        label: '',
        weekdays: [1, 2, 3, 4, 5],
        start: '09:00',
        end: '16:00',
        timezone: 'Europe/Berlin',
        enabled: true,
      },
    })
  })

  it('shows the server reason in the form when it refuses the window', async () => {
    windows = []
    await openSection()
    await openNewForm()
    await userEvent.type(screen.getByLabelText('Name'), 'Backwards')
    nextFailure = invalidMessage
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(invalidMessage)
    expect(screen.getByRole('heading', { name: 'New change window' })).toBeInTheDocument()
  })

  it('deletes a window only after the person confirms', async () => {
    windows = [windowFixture({ id: 1, name: 'Weekday prod window' })]
    await openSection()
    await userEvent.click(
      within(rowOf('Weekday prod window')).getByRole('button', {
        name: 'Delete Weekday prod window',
      }),
    )
    expect(sent).toHaveLength(0)
    await userEvent.click(screen.getByRole('button', { name: 'Delete change window' }))

    await waitFor(() => expect(sent).toEqual([{ method: 'DELETE', path: `${adminPath}/1` }]))
    await waitFor(() => expect(screen.queryByRole('row', { name: /Weekday prod window/ })).not.toBeInTheDocument())
  })

  it('uses the instance time zone for a new window', async () => {
    windows = []
    await openSection()
    await openNewForm()
    expect(screen.getByLabelText('Time zone')).toHaveValue(instanceZone)
  })

  it('fills the instance zone and first environment when the defaults arrive after the form opened', async () => {
    windows = []
    delayNext('GET', settingsPath, 200)
    delayNext('GET', inventoryPath, 200)
    await openSection()
    await openNewForm()
    await waitFor(() => expect(screen.getByLabelText('Time zone')).toHaveValue(instanceZone))
    expect(selectedValue(screen.getByLabelText('Environment name'))).toBe(firstEnvironment)
    await userEvent.type(screen.getByLabelText('Name'), 'Late defaults')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(sent).toHaveLength(1))
    expect(sent[0]!.body).toMatchObject({ environment: firstEnvironment, timezone: instanceZone })
  })

  it('posts an empty environment and the label when the window applies to a label', async () => {
    windows = []
    await openSection()
    await openNewForm()
    await userEvent.type(screen.getByLabelText('Name'), 'Dev label window')
    await userEvent.click(screen.getByRole('radio', { name: 'Label' }))
    await chooseOption(userEvent, screen.getByLabelText('Label name'), 'dev')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(sent).toHaveLength(1))
    expect(sent[0]!.body).toMatchObject({ environment: '', label: 'dev' })
  })

  it('posts an empty label when the window applies to an environment picked after a label', async () => {
    windows = []
    await openSection()
    await openNewForm()
    await userEvent.type(screen.getByLabelText('Name'), 'Hetzner window')
    await userEvent.click(screen.getByRole('radio', { name: 'Label' }))
    await chooseOption(userEvent, screen.getByLabelText('Label name'), 'dev')
    await userEvent.click(screen.getByRole('radio', { name: 'Environment' }))
    await chooseOption(userEvent, screen.getByLabelText('Environment name'), 'hetzner-02')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(sent).toHaveLength(1))
    expect(sent[0]!.body).toMatchObject({ environment: 'hetzner-02', label: '' })
  })

  it('shows the server reason when a delete is refused', async () => {
    windows = [windowFixture({ id: 1, name: 'Weekday prod window' })]
    server.use(
      http.delete(`${adminPath}/:id`, () =>
        HttpResponse.json({ error: { code: 'conflict', message: 'A queued run still uses this window' } }, { status: 409 }),
      ),
    )
    await openSection()
    await userEvent.click(within(rowOf('Weekday prod window')).getByRole('button', { name: 'Delete Weekday prod window' }))
    await userEvent.click(screen.getByRole('button', { name: 'Delete change window' }))

    expect(await screen.findByText('A queued run still uses this window')).toBeInTheDocument()
    expect(rowOf('Weekday prod window')).toBeInTheDocument()
  })

  it('takes start and end as HH:MM text, with 24:00 allowed for the end', async () => {
    windows = []
    await openSection()
    await openNewForm()
    expect(screen.getByLabelText('Start')).toHaveAttribute('placeholder', 'HH:MM')
    expect(screen.getByLabelText('End')).toHaveAttribute('placeholder', 'HH:MM')
    await userEvent.type(screen.getByLabelText('Name'), 'Evening window')
    await userEvent.clear(screen.getByLabelText('Start'))
    await userEvent.type(screen.getByLabelText('Start'), '08:30')
    await userEvent.clear(screen.getByLabelText('End'))
    await userEvent.type(screen.getByLabelText('End'), '24:00')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(sent).toHaveLength(1))
    expect(sent[0]!.body).toMatchObject({ start: '08:30', end: '24:00' })
  })
})
