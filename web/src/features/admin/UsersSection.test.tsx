import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import type { AdminUser } from '../../api/types'
import { renderApp } from '../../test/render'
import {
  accessManagerMe,
  adminMe,
  connectionsManagerMe,
  delayNext,
  failNext,
  mockState,
  requests,
  server,
  viewerMe,
} from '../../test/server'
import { chooseOption } from '../../test/select'

let queryClient: ReturnType<typeof renderApp>['queryClient']

async function openUsers(me = adminMe) {
  const user = userEvent.setup()
  queryClient = renderApp(<App />, { route: '/admin/users', me }).queryClient
  await screen.findByRole('table', { name: 'Users' })
  return user
}

// TanStack keeps a mutation's variables in its state; the password must not be left there.
const mutationCacheText = () => JSON.stringify(queryClient.getMutationCache().getAll().map((mutation) => mutation.state))

function rowOf(name: string) {
  return screen.getByRole('row', { name: new RegExp(name) })
}

const patches = () => requests.filter((r) => r.method === 'PATCH' && r.path.startsWith('/api/v1/admin/users/'))
const creates = () => requests.filter((r) => r.method === 'POST' && r.path === '/api/v1/admin/users')

async function fillCreateForm(
  user: ReturnType<typeof userEvent.setup>,
  values: { name: string; email: string; password: string; kind?: string },
) {
  if (values.name) {
    await user.type(screen.getByLabelText('Name'), values.name)
  }
  await user.type(screen.getByLabelText('Email'), values.email)
  await user.type(screen.getByLabelText('Password'), values.password)
  if (values.kind) {
    await chooseOption(user, screen.getByLabelText('Sign-in kind'), values.kind)
  }
}

describe('the users section', () => {
  it('lists each user with email, sign-in kind in words, groups, last sign-in and state', async () => {
    await openUsers()
    const dana = within(rowOf('Dana Levi'))
    expect(dana.getByText('dana@example.com')).toBeInTheDocument()
    expect(dana.getByText('Single sign-on')).toBeInTheDocument()
    expect(dana.getByText('Administrators')).toBeInTheDocument()
    expect(dana.getByText('Enabled')).toBeInTheDocument()
    const ci = within(rowOf('ci-pipeline'))
    expect(ci.getByText('Service')).toBeInTheDocument()
    expect(ci.getByText('Never')).toBeInTheDocument()
    expect(ci.getByText('QA')).toBeInTheDocument()
  })

  it('shows a loading state, then the table', async () => {
    delayNext('GET', '/api/v1/admin/users', 50)
    renderApp(<App />, { route: '/admin/users', me: accessManagerMe })
    expect(await screen.findByText('Loading')).toBeInTheDocument()
    expect(await screen.findByRole('table', { name: 'Users' })).toBeInTheDocument()
  })

  it('shows a readable error with a retry when the list cannot be loaded', async () => {
    const user = userEvent.setup()
    failNext('GET', '/api/v1/admin/users', 500, 'internal', 'The database is down')
    renderApp(<App />, { route: '/admin/users', me: accessManagerMe })
    expect(await screen.findByText('The database is down')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Try again' }))
    expect(await screen.findByRole('table', { name: 'Users' })).toBeInTheDocument()
  })

  it('says what to do when there are no users', async () => {
    server.use(http.get('/api/v1/admin/users', () => HttpResponse.json({ users: [] })))
    renderApp(<App />, { route: '/admin/users', me: adminMe })
    expect(await screen.findByText('No users yet')).toBeInTheDocument()
    expect(screen.getByLabelText('Name')).toBeInTheDocument()
    expect(screen.getByText(/Add the first user with the form below/)).toBeInTheDocument()
  })

  it('does not point a non-administrator at a form they cannot use when there are no users', async () => {
    server.use(http.get('/api/v1/admin/users', () => HttpResponse.json({ users: [] })))
    renderApp(<App />, { route: '/admin/users', me: accessManagerMe })
    expect(await screen.findByText('No users yet')).toBeInTheDocument()
    expect(screen.queryByText(/Add the first user/)).not.toBeInTheDocument()
  })

  it('is absent without manage_access and nothing is requested from it', async () => {
    renderApp(<App />, { route: '/admin/users', me: connectionsManagerMe })
    expect(await screen.findByText('You do not have access')).toBeInTheDocument()
    expect(screen.queryByRole('tab', { name: 'Users' })).not.toBeInTheDocument()
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(requests.filter((r) => r.path.startsWith('/api/v1/admin/users'))).toEqual([])
  })

  it('shows a person with no grants the no-access page and requests nothing', async () => {
    renderApp(<App />, { route: '/admin/users', me: viewerMe })
    await waitFor(() => expect(screen.getByText('You do not have access')).toBeInTheDocument())
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(screen.queryByRole('tab', { name: 'Users' })).not.toBeInTheDocument()
    expect(requests.filter((r) => r.path.startsWith('/api/v1/admin/'))).toEqual([])
  })

  it('hides the add-user form from someone who holds manage_access but is not an administrator', async () => {
    await openUsers(accessManagerMe)
    expect(screen.queryByRole('form', { name: 'Add a user' })).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Password')).not.toBeInTheDocument()
  })

  it('offers neither reset links nor Enable to someone who holds manage_access but is not an administrator', async () => {
    mockState().users = mockState().users.concat({
      id: 40,
      email: 'mira@example.com',
      name: 'Mira Local',
      source: 'local',
      disabled: false,
      groups: [],
      last_sign_in_at: null,
      created_at: '2026-10-06T10:00:00Z',
    }, {
      id: 41,
      email: 'dee@example.com',
      name: 'Dee Disabled',
      source: 'local',
      disabled: true,
      groups: [],
      last_sign_in_at: null,
      created_at: '2026-10-06T10:00:00Z',
    })
    await openUsers(accessManagerMe)
    expect(screen.getByRole('button', { name: 'Disable Mira Local' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^Create reset link/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^Enable / })).not.toBeInTheDocument()
  })

  describe('creating a user', () => {
    it('uses a password field that is never pre-filled', async () => {
      await openUsers()
      const password = screen.getByLabelText('Password')
      expect(password).toHaveAttribute('type', 'password')
      expect(password).toHaveValue('')
    })

    it('posts the new user, shows it in the table and clears the password', async () => {
      const user = await openUsers()
      await fillCreateForm(user, { name: 'Robot Two', email: 'robot2@example.com', password: 'a-long-enough-pass', kind: 'service' })
      await user.click(screen.getByRole('button', { name: 'Create user' }))
      expect(await screen.findByRole('row', { name: /Robot Two/ })).toBeInTheDocument()
      expect(creates()[0]?.body).toEqual({
        name: 'Robot Two',
        email: 'robot2@example.com',
        source: 'service',
        password: 'a-long-enough-pass',
      })
      expect(screen.getByLabelText('Password')).toHaveValue('')
      expect(screen.getByLabelText('Name')).toHaveValue('')
    })

    it('keeps the password out of the mutation cache after a successful create', async () => {
      const user = await openUsers()
      await fillCreateForm(user, { name: 'Robot Two', email: 'robot2@example.com', password: 'a-long-enough-pass' })
      await user.click(screen.getByRole('button', { name: 'Create user' }))
      await screen.findByRole('row', { name: /Robot Two/ })
      await waitFor(() => expect(mutationCacheText()).not.toContain('a-long-enough-pass'))
    })

    it('keeps the password out of the mutation cache after a failed create, and still shows the error', async () => {
      const user = await openUsers()
      failNext('POST', '/api/v1/admin/users', 500, 'internal', 'The database is down')
      await fillCreateForm(user, { name: 'Robot Two', email: 'robot2@example.com', password: 'a-long-enough-pass' })
      await user.click(screen.getByRole('button', { name: 'Create user' }))
      expect(await screen.findByText('The database is down')).toBeInTheDocument()
      await waitFor(() => expect(mutationCacheText()).not.toContain('a-long-enough-pass'))
    })

    it('shows field errors on their fields and sends nothing', async () => {
      const user = await openUsers()
      await fillCreateForm(user, { name: '', email: 'not-an-email', password: 'short' })
      await user.click(screen.getByRole('button', { name: 'Create user' }))
      expect(screen.getByLabelText('Name')).toBeInvalid()
      expect(screen.getByLabelText('Email')).toBeInvalid()
      expect(screen.getByLabelText('Password')).toBeInvalid()
      expect(screen.getByText('Password must be at least 12 characters')).toBeInTheDocument()
      expect(creates()).toEqual([])
      expect(screen.getByLabelText('Password')).toHaveValue('')
    })

    it('shows a duplicate email on the email field and clears the password', async () => {
      const user = await openUsers()
      await fillCreateForm(user, { name: 'Dana Two', email: 'dana@example.com', password: 'a-long-enough-pass' })
      await user.click(screen.getByRole('button', { name: 'Create user' }))
      expect(await screen.findByText(/already exists/)).toBeInTheDocument()
      expect(screen.getByLabelText('Email')).toBeInvalid()
      expect(screen.getByLabelText('Password')).toHaveValue('')
      expect(screen.getByLabelText('Name')).toHaveValue('Dana Two')
    })

    it('shows a server failure next to the form and clears the password', async () => {
      const user = await openUsers()
      failNext('POST', '/api/v1/admin/users', 500, 'internal', 'The database is down')
      await fillCreateForm(user, { name: 'Robot Two', email: 'robot2@example.com', password: 'a-long-enough-pass' })
      await user.click(screen.getByRole('button', { name: 'Create user' }))
      expect(await screen.findByText('The database is down')).toBeInTheDocument()
      expect(screen.getByLabelText('Password')).toHaveValue('')
    })

    it('says plainly when the server refuses the person', async () => {
      const user = await openUsers()
      failNext('POST', '/api/v1/admin/users', 403, 'forbidden', 'You may not do this')
      await fillCreateForm(user, { name: 'Robot Two', email: 'robot2@example.com', password: 'a-long-enough-pass' })
      await user.click(screen.getByRole('button', { name: 'Create user' }))
      expect(await screen.findByText('You may not do this')).toBeInTheDocument()
    })
  })

  describe('disabling and enabling', () => {
    it('asks first, saying sessions and tokens stop, and does nothing on cancel', async () => {
      const user = await openUsers()
      await user.click(within(rowOf('Omer Katz')).getByRole('button', { name: 'Disable Omer Katz' }))
      expect(screen.getByText(/sessions and tokens stop working/)).toBeInTheDocument()
      expect(patches()).toEqual([])
      await user.click(screen.getByRole('button', { name: 'Cancel' }))
      expect(screen.queryByText(/sessions and tokens stop working/)).not.toBeInTheDocument()
      expect(patches()).toEqual([])
    })

    it('moves focus to the confirm button and back to the row button on cancel', async () => {
      const user = await openUsers()
      await user.click(screen.getByRole('button', { name: 'Disable Omer Katz' }))
      expect(screen.getByRole('button', { name: 'Confirm disable of Omer Katz' })).toHaveFocus()
      await user.click(screen.getByRole('button', { name: 'Cancel' }))
      expect(screen.getByRole('button', { name: 'Disable Omer Katz' })).toHaveFocus()
    })

    it('disables on confirm with a PATCH and shows the state, then enables without asking', async () => {
      const user = await openUsers()
      await user.click(screen.getByRole('checkbox', { name: 'Show disabled users' }))
      await user.click(screen.getByRole('button', { name: 'Disable Omer Katz' }))
      await user.click(screen.getByRole('button', { name: 'Confirm disable of Omer Katz' }))
      expect(await within(rowOf('Omer Katz')).findByText('Disabled')).toBeInTheDocument()
      expect(patches()[0]).toMatchObject({ path: '/api/v1/admin/users/3', body: { disabled: true } })

      await user.click(screen.getByRole('button', { name: 'Enable Omer Katz' }))
      expect(await within(rowOf('Omer Katz')).findByText('Enabled')).toBeInTheDocument()
      expect(patches()[1]?.body).toEqual({ disabled: false })
    })

    it('warns when the open sessions of a disabled user could not be ended', async () => {
      server.use(
        http.patch('/api/v1/admin/users/3', () => HttpResponse.json({ ...mockState().users.find((u) => u.id === 3), disabled: true, sessions_revoked: false })),
      )
      const user = await openUsers()
      await user.click(screen.getByRole('button', { name: 'Disable Omer Katz' }))
      await user.click(screen.getByRole('button', { name: 'Confirm disable of Omer Katz' }))
      expect(await screen.findByText('Their open sessions could not be ended. They are refused on every request anyway.')).toBeInTheDocument()
    })

    it('shows no session warning when the sessions were ended', async () => {
      const user = await openUsers()
      await user.click(screen.getByRole('checkbox', { name: 'Show disabled users' }))
      await user.click(screen.getByRole('button', { name: 'Disable Omer Katz' }))
      await user.click(screen.getByRole('button', { name: 'Confirm disable of Omer Katz' }))
      await within(rowOf('Omer Katz')).findByText('Disabled')
      expect(screen.queryByText(/open sessions could not be ended/)).not.toBeInTheDocument()
    })

    it('shows the server message for a 409 that is not about the last admin', async () => {
      const user = await openUsers()
      failNext('PATCH', '/api/v1/admin/users/3', 409, 'conflict', 'Another change to this user is in progress')
      await user.click(screen.getByRole('button', { name: 'Disable Omer Katz' }))
      await user.click(screen.getByRole('button', { name: 'Confirm disable of Omer Katz' }))
      expect(await screen.findByText('Another change to this user is in progress')).toBeInTheDocument()
      expect(screen.queryByText('At least one enabled admin must remain')).not.toBeInTheDocument()
    })

    it('uses the last-admin wording when the server says so by code', async () => {
      const user = await openUsers()
      failNext('PATCH', '/api/v1/admin/users/3', 409, 'last_admin', 'Refused')
      await user.click(screen.getByRole('button', { name: 'Disable Omer Katz' }))
      await user.click(screen.getByRole('button', { name: 'Confirm disable of Omer Katz' }))
      expect(await screen.findByText('At least one enabled admin must remain')).toBeInTheDocument()
    })

    it('shows the busy state only on the row being enabled', async () => {
      for (const person of mockState().users.filter((candidate) => candidate.id === 3 || candidate.id === 4)) {
        person.disabled = true
      }
      const user = await openUsers()
      await user.click(screen.getByRole('checkbox', { name: 'Show disabled users' }))
      const [first, second] = screen.getAllByRole('button', { name: /^Enable / })
      delayNext('PATCH', '/api/v1/admin/users/3', 100)
      await user.click(first!)
      expect(first).toHaveAttribute('aria-busy', 'true')
      expect(second).toBeEnabled()
      expect(second).not.toHaveAttribute('aria-busy')
      await waitFor(() => expect(first).not.toHaveAttribute('aria-busy'))
    })

    it('asks for the updated permissions after any change to users', async () => {
      const user = await openUsers()
      const before = requests.filter((r) => r.method === 'GET' && r.path === '/api/v1/me').length
      await user.click(screen.getByRole('button', { name: 'Disable Omer Katz' }))
      await user.click(screen.getByRole('button', { name: 'Confirm disable of Omer Katz' }))
      await waitFor(() => expect(requests.filter((r) => r.method === 'GET' && r.path === '/api/v1/me')).toHaveLength(before + 1))
    })

    it('explains that at least one enabled admin must remain', async () => {
      const user = await openUsers()
      await user.click(screen.getByRole('button', { name: 'Disable Dana Levi' }))
      await user.click(screen.getByRole('button', { name: 'Confirm disable of Dana Levi' }))
      expect(await screen.findByText('At least one enabled admin must remain')).toBeInTheDocument()
      expect(within(rowOf('Dana Levi')).getByText('Enabled')).toBeInTheDocument()
    })
  })

  describe('hiding disabled users', () => {
    function addDisabled() {
      mockState().users = mockState().users.concat({
        id: 41,
        email: 'dee@example.com',
        name: 'Dee Disabled',
        source: 'local',
        disabled: true,
        groups: [],
        last_sign_in_at: null,
        created_at: '2026-10-06T10:00:00Z',
      })
    }

    it('hides disabled users until Show disabled users is ticked, and hides them again when it is cleared', async () => {
      addDisabled()
      const user = await openUsers()
      expect(screen.queryByRole('row', { name: /Dee Disabled/ })).not.toBeInTheDocument()
      expect(within(rowOf('Omer Katz')).getByText('Enabled')).toBeInTheDocument()
      const toggle = screen.getByRole('checkbox', { name: 'Show disabled users' })
      expect(toggle).not.toBeChecked()
      await user.click(toggle)
      expect(within(rowOf('Dee Disabled')).getByText('Disabled')).toBeInTheDocument()
      await user.click(toggle)
      expect(screen.queryByRole('row', { name: /Dee Disabled/ })).not.toBeInTheDocument()
    })

    it('does not remember the choice in browser storage', async () => {
      addDisabled()
      const user = await openUsers()
      await user.click(screen.getByRole('checkbox', { name: 'Show disabled users' }))
      expect(window.localStorage.length).toBe(0)
      expect(window.sessionStorage.length).toBe(0)
    })
  })

  describe('deleting a user', () => {
    const deletes = () => requests.filter((r) => r.method === 'DELETE' && r.path.startsWith('/api/v1/admin/users/'))

    it('asks first and sends nothing on Go back', async () => {
      const user = await openUsers()
      await user.click(within(rowOf('Omer Katz')).getByRole('button', { name: 'Delete Omer Katz' }))
      const dialog = await screen.findByRole('dialog')
      expect(within(dialog).getByText('Delete Omer Katz?')).toBeInTheDocument()
      await user.click(within(dialog).getByRole('button', { name: 'Go back' }))
      expect(deletes()).toEqual([])
      expect(screen.getByRole('row', { name: /Omer Katz/ })).toBeInTheDocument()
    })

    it('deletes on confirm and removes the row', async () => {
      const user = await openUsers()
      await user.click(within(rowOf('Omer Katz')).getByRole('button', { name: 'Delete Omer Katz' }))
      await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete user' }))
      await waitFor(() => expect(screen.queryByRole('row', { name: /Omer Katz/ })).not.toBeInTheDocument())
      expect(deletes()).toHaveLength(1)
      expect(deletes()[0]).toMatchObject({ path: '/api/v1/admin/users/3' })
    })

    it("shows the server's message when the user has history, and keeps the row", async () => {
      const reason = 'this user has history (runs, approvals, freezes, schedules or audit entries) and can only be disabled'
      server.use(http.delete('/api/v1/admin/users/3', () => HttpResponse.json({ error: { code: 'conflict', message: reason } }, { status: 409 })))
      const user = await openUsers()
      await user.click(within(rowOf('Omer Katz')).getByRole('button', { name: 'Delete Omer Katz' }))
      await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete user' }))
      expect(await screen.findByText(reason)).toBeInTheDocument()
      expect(screen.getByRole('row', { name: /Omer Katz/ })).toBeInTheDocument()
    })

    it('offers no Delete for the signed-in person', async () => {
      await openUsers()
      expect(screen.queryByRole('button', { name: 'Delete Dana Levi' })).not.toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Delete Omer Katz' })).toBeInTheDocument()
    })
  })

  describe('editing group membership', () => {
    it('lists groups as checkboxes ticked for the current memberships', async () => {
      const user = await openUsers()
      await user.click(screen.getByRole('button', { name: 'Edit groups of Omer Katz' }))
      expect(await screen.findByRole('checkbox', { name: 'QA' })).toBeChecked()
      expect(screen.getByRole('checkbox', { name: 'Administrators' })).not.toBeChecked()
    })

    it('saves the chosen groups and updates the row', async () => {
      const user = await openUsers()
      await user.click(screen.getByRole('button', { name: 'Edit groups of Omer Katz' }))
      await user.click(await screen.findByRole('checkbox', { name: 'Administrators' }))
      await user.click(screen.getByRole('button', { name: 'Save groups' }))
      await waitFor(() => expect(within(rowOf('Omer Katz')).getByText('Administrators')).toBeInTheDocument())
      expect(patches()[0]).toMatchObject({ path: '/api/v1/admin/users/3', body: { group_ids: [1, 2] } })
      expect(screen.queryByRole('button', { name: 'Save groups' })).not.toBeInTheDocument()
    })

    it('shows groups that come from single sign-on read-only and sends only the manual ones', async () => {
      const user = await openUsers()
      await user.click(screen.getByRole('button', { name: 'Edit groups of Lior Amar' }))
      await user.click(await screen.findByRole('checkbox', { name: 'Administrators' }))
      const readOnly = screen.getByText('From single sign-on')
      expect(readOnly).toBeInTheDocument()
      expect(within(readOnly.closest('li') ?? document.body).getByText('QA')).toBeInTheDocument()
      expect(screen.queryByRole('checkbox', { name: 'QA' })).not.toBeInTheDocument()
      await user.click(screen.getByRole('button', { name: 'Save groups' }))
      await waitFor(() => expect(patches()).toHaveLength(1))
      expect(patches()[0]).toMatchObject({ path: '/api/v1/admin/users/5', body: { group_ids: [1] } })
      // The membership from the identity provider is untouched.
      expect(mockState().users.find((u) => u.id === 5)?.groups).toEqual([
        { id: 1, name: 'Administrators', source: 'manual' },
        { id: 2, name: 'QA', source: 'idp' },
      ])
    })

    it('shows a failed save next to the editor and keeps it open', async () => {
      const user = await openUsers()
      await user.click(screen.getByRole('button', { name: 'Edit groups of Omer Katz' }))
      await user.click(await screen.findByRole('checkbox', { name: 'Administrators' }))
      failNext('PATCH', '/api/v1/admin/users/3', 403, 'forbidden', 'You may not do this')
      await user.click(screen.getByRole('button', { name: 'Save groups' }))
      expect(await screen.findByText('You may not do this')).toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Save groups' })).toBeInTheDocument()
    })

    it('shows the last-admin message when removing the only administrator group member', async () => {
      const user = await openUsers()
      await user.click(screen.getByRole('button', { name: 'Edit groups of Dana Levi' }))
      await user.click(await screen.findByRole('checkbox', { name: 'Administrators' }))
      await user.click(screen.getByRole('button', { name: 'Save groups' }))
      expect(await screen.findByText('At least one enabled admin must remain')).toBeInTheDocument()
      expect(mockState().users.find((u) => u.id === 1)?.groups).toHaveLength(1)
    })
  })

  describe('creating a reset link', () => {
    const resetPosts = () => requests.filter((r) => r.method === 'POST' && r.path.endsWith('/password-reset'))

    // Replaces any row with the same id: id 7 is otherwise the preset Ron Shapira.
    function addUser(over: Partial<AdminUser>) {
      const user: AdminUser = {
        id: 7,
        email: 'mira@example.com',
        name: 'Mira Local',
        source: 'local',
        disabled: false,
        groups: [],
        last_sign_in_at: null,
        created_at: '2026-10-06T10:00:00Z',
        ...over,
      }
      mockState().users = mockState().users.filter((existing) => existing.id !== user.id).concat(user)
    }

    it('offers the button for an enabled local user who is not the signed-in person', async () => {
      addUser({})
      await openUsers()
      expect(screen.getByRole('button', { name: 'Create reset link for Mira Local' })).toBeInTheDocument()
    })

    it('hides the button for a single sign-on user, for the signed-in person and for a disabled user', async () => {
      addUser({ id: 30, name: 'Dee Disabled', email: 'dee@example.com', disabled: true })
      mockState().users[0]!.source = 'local'
      await openUsers()
      expect(screen.queryByRole('button', { name: 'Create reset link for Omer Katz' })).not.toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'Create reset link for Dana Levi' })).not.toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'Create reset link for Dee Disabled' })).not.toBeInTheDocument()
    })

    it('posts to the reset endpoint and shows the link once, with a copy button', async () => {
      addUser({})
      const user = await openUsers()
      await user.click(screen.getByRole('button', { name: 'Create reset link for Mira Local' }))

      expect(resetPosts()[0]?.path).toBe('/api/v1/admin/users/7/password-reset')
      expect(await screen.findByTestId('reset-link-value')).toHaveTextContent('https://yumdrake.example.test/reset-password#mock-reset-token')
      expect(screen.getByText(/Reset link for Mira Local\. This is the only time it is shown\. It expires/)).toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Copy link' })).toBeInTheDocument()
    })

    it('keeps the link out of the mutation cache', async () => {
      addUser({})
      const user = await openUsers()
      await user.click(screen.getByRole('button', { name: 'Create reset link for Mira Local' }))
      await screen.findByTestId('reset-link-value')
      expect(mutationCacheText()).not.toContain('mock-reset-token')
    })
  })
})
