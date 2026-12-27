import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { accessManagerMe, failNext, mockState, requests } from '../../test/server'
import { chooseOption, optionLabels, selectedValue } from '../../test/select'

const GLOBAL_ACTIONS = [
  ['Manage jobs', 'manage_jobs'],
  ['Manage connections', 'manage_connections'],
  ['Manage access', 'manage_access'],
  ['Manage secrets', 'manage_secrets'],
  ['View inventory', 'view_inventory'],
  ['Manage inventory', 'manage_inventory'],
  ['View secrets', 'view_secrets'],
  ['View audit log', 'view_audit'],
] as const

async function openGroups(me = accessManagerMe) {
  const rendered = renderApp(<App />, { route: '/admin/groups', me })
  await screen.findByRole('region', { name: 'QA' })
  return rendered
}

const group = (name: string) => screen.getByRole('region', { name })

type User = ReturnType<typeof userEvent.setup>

const grantPosts = () => requests.filter((r) => r.method === 'POST' && r.path === '/api/v1/admin/grants')

/** Choose the scope kind of the add-grant form: "Any environment", "Specific labels" or "Specific environments". */
async function chooseScope(user: User, form: HTMLElement, kind: string) {
  await user.click(within(form).getByRole('radio', { name: kind }))
}

/** Tick the named values of a checkbox list ("Labels" or "Environments") in the form. */
async function tick(user: User, form: HTMLElement, list: string, ...values: string[]) {
  const box = within(form).getByRole('group', { name: list })
  for (const value of values) await user.click(within(box).getByRole('checkbox', { name: value }))
}

async function startGrant(user: ReturnType<typeof userEvent.setup>, groupName: string, actionLabel: string) {
  const form = within(group(groupName)).getByRole('form', { name: `Add grant to ${groupName}` })
  await chooseOption(user, within(form).getByLabelText('Action'), actionLabel)
  return form
}

describe('the groups and permissions section', () => {

  it('filters the group cards by a permission and sorts them by members', async () => {
    const user = userEvent.setup()
    await openGroups()
    await user.click(screen.getByRole('button', { name: 'Sort: Name, A to Z' }))
    await user.click(screen.getByRole('radio', { name: 'Members' }))
    await user.keyboard('{Escape}')
    const order = screen.getAllByRole('heading', { level: 2 }).map((heading) => heading.textContent)
    expect(order.indexOf('QA')).toBeLessThan(order.indexOf('Administrators'))
    await user.click(within(screen.getByRole('group', { name: 'Filter and sort' })).getByRole('button', { name: 'Type' }))
    await user.click(within(screen.getByRole('dialog', { name: 'Type' })).getByRole('checkbox', { name: /^Administrator/ }))
    expect(screen.queryByRole('region', { name: 'QA' })).not.toBeInTheDocument()
    expect(screen.getByRole('region', { name: 'Administrators' })).toBeInTheDocument()
  })

  it('keeps the administrator groups when a permission is chosen, since they can do everything', async () => {
    const user = userEvent.setup()
    await openGroups()
    const bar = within(screen.getByRole('group', { name: 'Filter and sort' }))
    await user.click(bar.getByRole('button', { name: 'Permission' }))
    const dialog = within(screen.getByRole('dialog', { name: 'Permission' }))
    const boxes = () => dialog.getAllByRole('checkbox')
    await user.click(boxes().find((box) => !/^No grants/.test(box.closest('label')?.textContent ?? ''))!)
    expect(screen.getByRole('region', { name: 'Administrators' })).toBeInTheDocument()
  })

  it('sorts the grants of a group from a column header', async () => {
    const user = userEvent.setup()
    await openGroups()
    const actions = () => within(group('QA')).getAllByRole('row').slice(1).map((row) => within(row).getAllByRole('cell')[0]?.textContent)
    const before = actions()
    await user.click(within(group('QA')).getByRole('button', { name: 'Action' }))
    const after = actions()
    expect(after).toEqual([...before].sort((a, b) => (a ?? '').localeCompare(b ?? '')))
  })
  it('lists each group with its member count, admin switch and grants in words', async () => {
    await openGroups()
    const qa = within(group('QA'))
    expect(qa.getByRole('switch', { name: 'Administrator group: QA' })).not.toBeChecked()
    expect(group('QA')).toHaveTextContent(/\d+ members?/)
    const grants = qa.getByRole('table', { name: 'Grants of QA' })
    expect(within(grants).getByText('Run jobs')).toBeInTheDocument()
    expect(within(grants).getByText('View logs')).toBeInTheDocument()
    const approve = within(grants).getByRole('row', { name: /Approve runs/ })
    expect(approve).toHaveTextContent('Label preprod')
    expect(approve).toHaveTextContent('Portal')
    expect(within(group('Administrators')).getByRole('switch', { name: 'Administrator group: Administrators' })).toBeChecked()
  })

  it('shows an empty state for a group without grants and for no mappings', async () => {
    mockState().mappings = []
    mockState().grants = []
    await openGroups()
    expect(within(group('QA')).getByText('No grants yet')).toBeInTheDocument()
    expect(within(group('QA')).getByText(/A group with no grants can only view/)).toBeInTheDocument()
    expect(screen.getByText('No identity provider groups are mapped')).toBeInTheDocument()
  })

  it('tells that an administrator group needs no grants', async () => {
    await openGroups()
    const admins = within(group('Administrators'))
    expect(admins.getByText('Administrators can do everything. Grants are not needed for this group.')).toBeInTheDocument()
    expect(admins.queryByText(/can only view/)).not.toBeInTheDocument()
  })

  it('shows an empty state when there are no groups', async () => {
    mockState().groups = []
    mockState().grants = []
    renderApp(<App />, { route: '/admin/groups', me: accessManagerMe })
    expect(await screen.findByText('No groups yet')).toBeInTheDocument()
    expect(screen.getByLabelText('Group name')).toBeInTheDocument()
  })

  it('creates a group and shows it', async () => {
    const user = userEvent.setup()
    await openGroups()
    await user.type(screen.getByLabelText('Group name'), 'Release managers')
    await user.click(screen.getByRole('button', { name: 'Create group' }))
    expect(await screen.findByRole('region', { name: 'Release managers' })).toBeInTheDocument()
    expect(requests.find((r) => r.method === 'POST' && r.path === '/api/v1/admin/groups')?.body).toEqual({ name: 'Release managers' })
    expect(screen.getByLabelText('Group name')).toHaveValue('')
  })

  it('shows the server error next to the create form', async () => {
    const user = userEvent.setup()
    await openGroups()
    await user.type(screen.getByLabelText('Group name'), 'QA')
    await user.click(screen.getByRole('button', { name: 'Create group' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/already exists/)
  })

  it('makes a group an admin group with PATCH admin', async () => {
    const user = userEvent.setup()
    await openGroups()
    await user.click(within(group('QA')).getByRole('switch', { name: 'Administrator group: QA' }))
    await waitFor(() => expect(within(group('QA')).getByRole('switch', { name: 'Administrator group: QA' })).toBeChecked())
    const patch = requests.find((r) => r.method === 'PATCH' && r.path === '/api/v1/admin/groups/2')
    expect(patch?.body).toEqual({ admin: true })
  })

  it.each([
    ['makes a group an admin group', async (user: ReturnType<typeof userEvent.setup>) => {
      await user.click(within(group('QA')).getByRole('switch', { name: 'Administrator group: QA' }))
    }],
    ['creates a group', async (user: ReturnType<typeof userEvent.setup>) => {
      await user.type(screen.getByLabelText('Group name'), 'Release managers')
      await user.click(screen.getByRole('button', { name: 'Create group' }))
    }],
    ['removes a grant', async (user: ReturnType<typeof userEvent.setup>) => {
      const row = within(group('QA')).getByRole('row', { name: /View logs/ })
      await user.click(within(row).getByRole('button', { name: 'Remove grant' }))
      await user.click(within(row).getByRole('button', { name: 'Confirm remove' }))
    }],
    ['removes a mapping', async (user: ReturnType<typeof userEvent.setup>) => {
      const row = screen.getByRole('row', { name: /eng-qa/ })
      await user.click(within(row).getByRole('button', { name: 'Remove mapping' }))
      await user.click(within(row).getByRole('button', { name: 'Confirm remove' }))
    }],
  ])('asks for the updated permissions after the person %s', async (_name, act) => {
    const user = userEvent.setup()
    await openGroups()
    const meRequests = () => requests.filter((r) => r.method === 'GET' && r.path === '/api/v1/me').length
    const before = meRequests()
    await act(user)
    await waitFor(() => expect(meRequests()).toBe(before + 1))
  })

  it('says at least one admin must remain when the last admin group is turned off', async () => {
    const user = userEvent.setup()
    await openGroups()
    await user.click(within(group('Administrators')).getByRole('switch', { name: 'Administrator group: Administrators' }))
    expect(await within(group('Administrators')).findByRole('alert')).toHaveTextContent('At least one enabled admin must remain')
    expect(within(group('Administrators')).getByRole('switch', { name: 'Administrator group: Administrators' })).toBeChecked()
  })

  it('shows a 403 on the admin switch in place', async () => {
    const user = userEvent.setup()
    await openGroups()
    failNext('PATCH', '/api/v1/admin/groups/2', 403, 'forbidden', 'You may not change groups')
    await user.click(within(group('QA')).getByRole('switch', { name: 'Administrator group: QA' }))
    expect(await within(group('QA')).findByRole('alert')).toHaveTextContent('You may not change groups')
  })

  it('adds a scoped grant with label, environment and folder choices from the inventory and folders', async () => {
    const user = userEvent.setup()
    await openGroups()
    const form = await startGrant(user, 'QA', 'Restore versions')
    await chooseScope(user, form, 'Specific environments')
    expect(within(within(form).getByRole('group', { name: 'Environments' })).getByRole('checkbox', { name: 'hetzner-01' })).toBeInTheDocument()
    expect(await optionLabels(user, within(form).getByLabelText('Folder'))).toContain('Releases')
    await chooseScope(user, form, 'Specific labels')
    await tick(user, form, 'Labels', 'prod')
    await chooseOption(user, within(form).getByLabelText('Folder'), 'Releases')
    await user.click(within(form).getByRole('button', { name: 'Add grant' }))
    const row = await within(group('QA')).findByRole('row', { name: /Restore versions/ })
    expect(row).toHaveTextContent('Label prod')
    expect(row).toHaveTextContent('Releases')
    const post = requests.find((r) => r.method === 'POST' && r.path === '/api/v1/admin/grants')
    expect(post?.body).toEqual({ group_id: 2, action: 'restore', label: 'prod', folder_id: 3 })
  })

  it('names a nested folder by its full path in the grant form and in the grant row', async () => {
    const user = userEvent.setup()
    await openGroups()
    const form = await startGrant(user, 'QA', 'Restore versions')
    expect(await optionLabels(user, within(form).getByLabelText('Folder'))).toContain('Backend / Payments')
    await chooseOption(user, within(form).getByLabelText('Folder'), 'Backend / Payments')
    await user.click(within(form).getByRole('button', { name: 'Add grant' }))
    const row = await within(group('QA')).findByRole('row', { name: /Restore versions/ })
    expect(row).toHaveTextContent('Backend / Payments')
  })

  it('offers the inventory labels as checkboxes and accepts a new valid one next to them', async () => {
    const user = userEvent.setup()
    await openGroups()
    const form = await startGrant(user, 'QA', 'Run jobs')
    await chooseScope(user, form, 'Specific labels')
    const labels = within(form).getByRole('group', { name: 'Labels' })
    await waitFor(() =>
      expect(within(labels).getAllByRole('checkbox').map((box) => (box as HTMLInputElement).value)).toEqual(['dev', 'preprod', 'prod']),
    )
    await user.type(within(form).getByLabelText('Other label'), 'staging-eu')
    await user.click(within(form).getByRole('button', { name: 'Add grant' }))
    await waitFor(() => expect(grantPosts()).toHaveLength(1))
    expect(grantPosts()[0]?.body).toEqual({ group_id: 2, action: 'run', label: 'staging-eu' })
  })

  it('shows the label format message and does not submit an invalid label', async () => {
    const user = userEvent.setup()
    await openGroups()
    const form = await startGrant(user, 'QA', 'Run jobs')
    await chooseScope(user, form, 'Specific labels')
    await user.type(within(form).getByLabelText('Other label'), 'Bad Label')
    expect(within(form).getByRole('alert')).toHaveTextContent(
      'A label is lowercase letters, digits and hyphens, starting with a letter, at most 32 characters',
    )
    await user.click(within(form).getByRole('button', { name: 'Add grant' }))
    expect(grantPosts()).toHaveLength(0)
  })

  it('adds an environment-scoped grant', async () => {
    const user = userEvent.setup()
    await openGroups()
    const form = await startGrant(user, 'QA', 'Cancel runs')
    await chooseScope(user, form, 'Specific environments')
    await tick(user, form, 'Environments', 'hetzner-02')
    await user.click(within(form).getByRole('button', { name: 'Add grant' }))
    expect(await within(group('QA')).findByRole('row', { name: /Cancel runs/ })).toHaveTextContent('Environment hetzner-02')
    expect(grantPosts()[0]?.body).toEqual({ group_id: 2, action: 'cancel', environment: 'hetzner-02' })
  })

  it('lets a grant carry labels or environments, never both: the scope kind decides', async () => {
    const user = userEvent.setup()
    await openGroups()
    const form = await startGrant(user, 'QA', 'Run jobs')
    expect(within(form).getByRole('radio', { name: 'Any environment' })).toBeChecked()
    expect(within(form).queryByRole('group', { name: 'Labels' })).not.toBeInTheDocument()
    expect(within(form).queryByRole('group', { name: 'Environments' })).not.toBeInTheDocument()

    await chooseScope(user, form, 'Specific labels')
    await tick(user, form, 'Labels', 'dev')
    await chooseScope(user, form, 'Specific environments')
    expect(within(form).queryByRole('group', { name: 'Labels' })).not.toBeInTheDocument()
    await tick(user, form, 'Environments', 'hetzner-01')
    await user.click(within(form).getByRole('button', { name: 'Add grant' }))
    await waitFor(() => expect(grantPosts()).toHaveLength(1))
    expect(grantPosts()[0]?.body).toEqual({ group_id: 2, action: 'run', environment: 'hetzner-01' })
  })

  it('adds one grant per ticked label with the same action and folder, then refreshes the list once', async () => {
    const user = userEvent.setup()
    await openGroups()
    const form = await startGrant(user, 'QA', 'Restore versions')
    await chooseScope(user, form, 'Specific labels')
    await tick(user, form, 'Labels', 'dev', 'preprod')
    await chooseOption(user, within(form).getByLabelText('Folder'), 'Releases')
    const listReads = () => requests.filter((r) => r.method === 'GET' && r.path === '/api/v1/admin/grants').length
    const before = listReads()
    await user.click(within(form).getByRole('button', { name: 'Add grant' }))
    await waitFor(() => expect(grantPosts()).toHaveLength(2))
    expect(grantPosts().map((r) => r.body)).toEqual([
      { group_id: 2, action: 'restore', label: 'dev', folder_id: 3 },
      { group_id: 2, action: 'restore', label: 'preprod', folder_id: 3 },
    ])
    const row = await within(group('QA')).findByRole('row', { name: /Restore versions/ })
    await waitFor(() => expect(row).toHaveTextContent('Labels dev, preprod'))
    expect(listReads()).toBe(before + 1)
    expect(within(form).getByRole('checkbox', { name: 'dev' })).not.toBeChecked()
  })

  it('adds one grant per ticked environment', async () => {
    const user = userEvent.setup()
    await openGroups()
    const form = await startGrant(user, 'QA', 'Cancel runs')
    await chooseScope(user, form, 'Specific environments')
    await tick(user, form, 'Environments', 'hetzner-01', 'hetzner-02')
    await user.click(within(form).getByRole('button', { name: 'Add grant' }))
    await waitFor(() => expect(grantPosts()).toHaveLength(2))
    expect(grantPosts().map((r) => r.body)).toEqual([
      { group_id: 2, action: 'cancel', environment: 'hetzner-01' },
      { group_id: 2, action: 'cancel', environment: 'hetzner-02' },
    ])
  })

  it('on a partial failure names the failed value, keeps it ticked and does not retry the one that worked', async () => {
    const user = userEvent.setup()
    await openGroups()
    const form = await startGrant(user, 'QA', 'Cancel runs')
    await chooseScope(user, form, 'Specific labels')
    await tick(user, form, 'Labels', 'dev', 'preprod')
    // Requests go out in the order ticked, so the first one (dev) fails and preprod succeeds.
    failNext('POST', '/api/v1/admin/grants', 403, 'forbidden', 'You may not grant this scope')
    await user.click(within(form).getByRole('button', { name: 'Add grant' }))
    const alert = await within(form).findByRole('alert')
    expect(alert).toHaveTextContent('dev')
    expect(alert).toHaveTextContent('You may not grant this scope')
    expect(alert).not.toHaveTextContent('preprod')
    expect(within(form).getByRole('checkbox', { name: 'dev' })).toBeChecked()
    expect(within(form).getByRole('checkbox', { name: 'preprod' })).not.toBeChecked()
    expect(grantPosts()).toHaveLength(2)

    await user.click(within(form).getByRole('button', { name: 'Add grant' }))
    await waitFor(() => expect(grantPosts()).toHaveLength(3))
    expect(grantPosts()[2]?.body).toEqual({ group_id: 2, action: 'cancel', label: 'dev' })
    await waitFor(() => expect(within(form).queryByRole('alert')).not.toBeInTheDocument())
  })

  it('shows grants of the same action and folder as one row listing all their labels and environments', async () => {
    mockState().grants.push(
      { id: 90, group_id: 2, action: 'cancel', label: 'dev', environment: '', folder_id: 0 },
      { id: 91, group_id: 2, action: 'cancel', label: 'staging', environment: '', folder_id: 0 },
      { id: 92, group_id: 2, action: 'cancel', label: '', environment: 'hetzner-01', folder_id: 0 },
      { id: 93, group_id: 2, action: 'cancel', label: 'dev', environment: '', folder_id: 3 },
    )
    await openGroups()
    const rows = within(group('QA')).getAllByRole('row', { name: /Cancel runs/ })
    expect(rows).toHaveLength(2)
    expect(rows[0]).toHaveTextContent('Labels dev, staging')
    expect(rows[0]).toHaveTextContent('Environment hetzner-01')
    expect(rows[0]).toHaveTextContent('Any folder')
    expect(rows[1]).toHaveTextContent('Label dev')
    expect(rows[1]).toHaveTextContent('Releases')
  })

  it('removes only the one grant of a grouped row whose value the person removes', async () => {
    mockState().grants.push(
      { id: 90, group_id: 2, action: 'cancel', label: 'dev', environment: '', folder_id: 0 },
      { id: 91, group_id: 2, action: 'cancel', label: 'staging', environment: '', folder_id: 0 },
    )
    const user = userEvent.setup()
    await openGroups()
    const row = within(group('QA')).getByRole('row', { name: /Cancel runs/ })
    await user.click(within(row).getByRole('button', { name: 'Remove label staging' }))
    expect(requests.some((r) => r.method === 'DELETE')).toBe(false)
    await user.click(within(row).getByRole('button', { name: 'Confirm remove' }))
    await waitFor(() => expect(requests.filter((r) => r.method === 'DELETE').map((r) => r.path)).toEqual(['/api/v1/admin/grants/91']))
    await waitFor(() => expect(within(group('QA')).getByRole('row', { name: /Cancel runs/ })).not.toHaveTextContent('staging'))
    expect(within(group('QA')).getByRole('row', { name: /Cancel runs/ })).toHaveTextContent('Label dev')
  })

  it.each(GLOBAL_ACTIONS)('never offers a scope for the global action %s', async (label, action) => {
    const user = userEvent.setup()
    await openGroups()
    // Pick a scoped action first so a leftover scope would be visible.
    const form = await startGrant(user, 'QA', 'Run jobs')
    await chooseScope(user, form, 'Specific labels')
    await tick(user, form, 'Labels', 'dev')
    await chooseOption(user, within(form).getByLabelText('Action'), label)
    expect(within(form).queryByRole('radio')).not.toBeInTheDocument()
    expect(within(form).queryByRole('group', { name: 'Labels' })).not.toBeInTheDocument()
    expect(within(form).queryByRole('group', { name: 'Environments' })).not.toBeInTheDocument()
    expect(within(form).queryByLabelText('Folder')).not.toBeInTheDocument()
    await user.click(within(form).getByRole('button', { name: 'Add grant' }))
    await waitFor(() => expect(requests.some((r) => r.method === 'POST' && r.path === '/api/v1/admin/grants')).toBe(true))
    const post = requests.filter((r) => r.method === 'POST' && r.path === '/api/v1/admin/grants').at(-1)
    expect(post?.body).toEqual({ group_id: 2, action })
  })

  it.each([
    ['Freeze deployments', 'freeze'],
    ['Lift freezes', 'lift_freeze'],
  ] as const)('offers %s with a label or environment scope and no folder', async (label, action) => {
    const user = userEvent.setup()
    await openGroups()
    const form = await startGrant(user, 'QA', label)
    expect(within(form).getByRole('radio', { name: 'Specific labels' })).toBeInTheDocument()
    expect(within(form).getByRole('radio', { name: 'Specific environments' })).toBeInTheDocument()
    expect(within(form).queryByLabelText('Folder')).not.toBeInTheDocument()
    await chooseScope(user, form, 'Specific labels')
    await tick(user, form, 'Labels', 'dev')
    await user.click(within(form).getByRole('button', { name: 'Add grant' }))
    const row = await within(group('QA')).findByRole('row', { name: new RegExp(label) })
    expect(row).toHaveTextContent('Label dev')
    expect(row).toHaveTextContent('Not scoped')
    const post = requests.filter((r) => r.method === 'POST' && r.path === '/api/v1/admin/grants').at(-1)
    expect(post?.body).toEqual({ group_id: 2, action, label: 'dev' })
  })

  it('offers Manage schedules with the same scopes as Run jobs, folder included', async () => {
    const user = userEvent.setup()
    await openGroups()
    const form = await startGrant(user, 'QA', 'Manage schedules')
    expect(within(form).getByRole('radio', { name: 'Specific labels' })).toBeInTheDocument()
    expect(within(form).getByLabelText('Folder')).toBeInTheDocument()
    await chooseScope(user, form, 'Specific labels')
    await tick(user, form, 'Labels', 'dev')
    await user.click(within(form).getByRole('button', { name: 'Add grant' }))
    const row = await within(group('QA')).findByRole('row', { name: /Manage schedules/ })
    expect(row).toHaveTextContent('Label dev')
    const post = requests.filter((r) => r.method === 'POST' && r.path === '/api/v1/admin/grants').at(-1)
    expect(post?.body).toMatchObject({ group_id: 2, action: 'manage_schedules', label: 'dev' })
  })

  it('offers Use the assistant with label, environment and folder fields', async () => {
    const user = userEvent.setup()
    await openGroups()
    const form = await startGrant(user, 'QA', 'Use the assistant')
    expect(within(form).getByRole('radio', { name: 'Specific labels' })).toBeInTheDocument()
    expect(within(form).getByRole('radio', { name: 'Specific environments' })).toBeInTheDocument()
    expect(within(form).getByLabelText('Folder')).toBeInTheDocument()
  })

  it('saving a use_assistant grant sends action use_assistant with its scope', async () => {
    const user = userEvent.setup()
    await openGroups()
    const form = await startGrant(user, 'QA', 'Use the assistant')
    await chooseScope(user, form, 'Specific labels')
    await tick(user, form, 'Labels', 'dev')
    await user.click(within(form).getByRole('button', { name: 'Add grant' }))
    const row = await within(group('QA')).findByRole('row', { name: /Use the assistant/ })
    expect(row).toHaveTextContent('Label dev')
    const post = requests.filter((r) => r.method === 'POST' && r.path === '/api/v1/admin/grants').at(-1)
    expect(post?.body).toMatchObject({ group_id: 2, action: 'use_assistant', label: 'dev' })
  })

  it('shows a grant error next to the add form', async () => {
    const user = userEvent.setup()
    await openGroups()
    const form = await startGrant(user, 'QA', 'Run jobs')
    failNext('POST', '/api/v1/admin/grants', 403, 'forbidden', 'You may not add grants')
    await user.click(within(form).getByRole('button', { name: 'Add grant' }))
    expect(await within(form).findByRole('alert')).toHaveTextContent('You may not add grants')
  })

  it('asks for confirmation before removing a grant', async () => {
    const user = userEvent.setup()
    await openGroups()
    const row = within(group('QA')).getByRole('row', { name: /View logs/ })
    await user.click(within(row).getByRole('button', { name: 'Remove grant' }))
    expect(requests.some((r) => r.method === 'DELETE')).toBe(false)
    await user.click(within(row).getByRole('button', { name: 'Keep grant' }))
    expect(requests.some((r) => r.method === 'DELETE')).toBe(false)
    await user.click(within(row).getByRole('button', { name: 'Remove grant' }))
    await user.click(within(row).getByRole('button', { name: 'Confirm remove' }))
    await waitFor(() => expect(within(group('QA')).queryByRole('row', { name: /View logs/ })).not.toBeInTheDocument())
    expect(requests.some((r) => r.method === 'DELETE' && r.path === '/api/v1/admin/grants/2')).toBe(true)
  })

  it('lists identity provider group mappings', async () => {
    await openGroups()
    const table = screen.getByRole('table', { name: 'Identity provider group mappings' })
    expect(within(table).getByText('eng-devops')).toBeInTheDocument()
    expect(selectedValue(within(within(table).getByRole('row', { name: /eng-qa/ })).getByLabelText('Yumdrake group for eng-qa'))).toBe('2')
  })

  it('adds, changes and removes a mapping', async () => {
    const user = userEvent.setup()
    await openGroups()
    await user.type(screen.getByLabelText('Identity provider group'), 'eng/ops team')
    await chooseOption(user, screen.getByLabelText('Yumdrake group'), 'QA')
    await user.click(screen.getByRole('button', { name: 'Add mapping' }))
    const row = await screen.findByRole('row', { name: /eng\/ops team/ })
    expect(requests.find((r) => r.method === 'PUT' && r.path === '/api/v1/admin/idp-mappings/eng%2Fops%20team')?.body).toEqual({
      group_id: 2,
    })

    await chooseOption(user, within(row).getByLabelText('Yumdrake group for eng/ops team'), 'Administrators')
    await waitFor(() => expect(mockState().mappings.find((m) => m.idp_group === 'eng/ops team')?.group_id).toBe(1))

    await user.click(within(row).getByRole('button', { name: 'Remove mapping' }))
    await user.click(within(row).getByRole('button', { name: 'Confirm remove' }))
    await waitFor(() => expect(screen.queryByRole('row', { name: /eng\/ops team/ })).not.toBeInTheDocument())
  })

})

describe('editing a grant', () => {
  const grantDeletes = () => requests.filter((r) => r.method === 'DELETE' && r.path.startsWith('/api/v1/admin/grants/'))
  const seedCancel = () =>
    mockState().grants.push(
      { id: 90, group_id: 2, action: 'cancel', label: 'dev', environment: '', folder_id: 0 },
      { id: 91, group_id: 2, action: 'cancel', label: 'staging', environment: '', folder_id: 0 },
    )

  async function openEditor(user: User, name: RegExp = /Edit grant Cancel runs/) {
    await openGroups()
    await user.click(within(group('QA')).getByRole('button', { name }))
    return within(group('QA')).getByRole('form', { name: 'Edit grant of QA' })
  }

  it('prefills the form from the row and offers Save changes and Cancel', async () => {
    seedCancel()
    const user = userEvent.setup()
    const form = await openEditor(user)
    expect(selectedValue(within(form).getByLabelText('Action'))).toBe('cancel')
    expect(within(form).getByRole('radio', { name: 'Specific labels' })).toBeChecked()
    expect(within(form).getByRole('checkbox', { name: 'dev' })).toBeChecked()
    expect(within(form).getByRole('checkbox', { name: 'staging' })).toBeChecked()
    expect(within(form).getByRole('checkbox', { name: 'preprod' })).not.toBeChecked()
    expect(within(form).getByRole('button', { name: 'Save changes' })).toBeInTheDocument()
    expect(within(form).getByRole('button', { name: 'Cancel' })).toBeInTheDocument()
    expect(within(group('QA')).queryByRole('form', { name: 'Add grant to QA' })).not.toBeInTheDocument()
  })

  it('creates only the newly ticked value', async () => {
    seedCancel()
    const user = userEvent.setup()
    const form = await openEditor(user)
    await tick(user, form, 'Labels', 'preprod')
    await user.click(within(form).getByRole('button', { name: 'Save changes' }))
    await waitFor(() => expect(within(group('QA')).queryByRole('form', { name: 'Edit grant of QA' })).not.toBeInTheDocument())
    expect(grantPosts().map((r) => r.body)).toEqual([{ group_id: 2, action: 'cancel', label: 'preprod' }])
    expect(grantDeletes()).toHaveLength(0)
    expect(within(group('QA')).getByRole('row', { name: /Cancel runs/ })).toHaveTextContent('Labels dev, staging, preprod')
  })

  it('deletes only the unticked value', async () => {
    seedCancel()
    const user = userEvent.setup()
    const form = await openEditor(user)
    await tick(user, form, 'Labels', 'staging')
    await user.click(within(form).getByRole('button', { name: 'Save changes' }))
    await waitFor(() => expect(grantDeletes().map((r) => r.path)).toEqual(['/api/v1/admin/grants/91']))
    expect(grantPosts()).toHaveLength(0)
  })

  it('creates every new grant before deleting the old ones when the action changes', async () => {
    seedCancel()
    const user = userEvent.setup()
    const form = await openEditor(user)
    await chooseOption(user, within(form).getByLabelText('Action'), 'Run jobs')
    await user.click(within(form).getByRole('button', { name: 'Save changes' }))
    await waitFor(() => expect(grantDeletes()).toHaveLength(2))
    const writes = requests.filter((r) => r.method !== 'GET' && r.path.startsWith('/api/v1/admin/grants'))
    expect(writes.map((r) => `${r.method} ${r.path}`)).toEqual([
      'POST /api/v1/admin/grants',
      'POST /api/v1/admin/grants',
      'DELETE /api/v1/admin/grants/90',
      'DELETE /api/v1/admin/grants/91',
    ])
    expect(grantPosts().map((r) => r.body)).toEqual([
      { group_id: 2, action: 'run', label: 'dev' },
      { group_id: 2, action: 'run', label: 'staging' },
    ])
  })

  it('deletes nothing when a create fails, names the value and keeps the editor open', async () => {
    seedCancel()
    const user = userEvent.setup()
    const form = await openEditor(user)
    await chooseOption(user, within(form).getByLabelText('Action'), 'Run jobs')
    failNext('POST', '/api/v1/admin/grants', 403, 'forbidden', 'You may not grant this scope')
    await user.click(within(form).getByRole('button', { name: 'Save changes' }))
    const alert = await within(form).findByRole('alert')
    expect(alert).toHaveTextContent('dev')
    expect(alert).toHaveTextContent('You may not grant this scope')
    expect(grantDeletes()).toHaveLength(0)
    expect(within(group('QA')).getByRole('form', { name: 'Edit grant of QA' })).toBeInTheDocument()
  })

  it('reports the old grants that are still there when a delete fails after the creates worked', async () => {
    seedCancel()
    const user = userEvent.setup()
    const form = await openEditor(user)
    await chooseOption(user, within(form).getByLabelText('Action'), 'Run jobs')
    failNext('DELETE', '/api/v1/admin/grants/90', 500, 'internal', 'Could not delete')
    await user.click(within(form).getByRole('button', { name: 'Save changes' }))
    const alert = await within(form).findByRole('alert')
    expect(alert).toHaveTextContent('still')
    expect(alert).toHaveTextContent('dev')
    expect(alert).not.toHaveTextContent('staging')
    expect(grantDeletes()).toHaveLength(2)
  })

  it('closes without any request when nothing changed', async () => {
    seedCancel()
    const user = userEvent.setup()
    const form = await openEditor(user)
    const before = requests.length
    await user.click(within(form).getByRole('button', { name: 'Save changes' }))
    expect(within(group('QA')).queryByRole('form', { name: 'Edit grant of QA' })).not.toBeInTheDocument()
    expect(requests.slice(before)).toEqual([])
  })

  it('closes on Cancel without any request', async () => {
    seedCancel()
    const user = userEvent.setup()
    const form = await openEditor(user)
    await tick(user, form, 'Labels', 'preprod')
    const before = requests.length
    await user.click(within(form).getByRole('button', { name: 'Cancel' }))
    expect(within(group('QA')).queryByRole('form', { name: 'Edit grant of QA' })).not.toBeInTheDocument()
    expect(within(group('QA')).getByRole('form', { name: 'Add grant to QA' })).toBeInTheDocument()
    expect(requests.slice(before)).toEqual([])
  })

  it('shows a short Edit button whose accessible name says which grant it edits', async () => {
    seedCancel()
    await openGroups()
    const button = within(group('QA')).getByRole('button', { name: /Edit grant Cancel runs/ })
    expect(button).toHaveTextContent(/^Edit$/)
  })

  it('offers no Edit for a legacy grant with both a label and an environment, which could only be widened', async () => {
    mockState().grants.push({ id: 96, group_id: 2, action: 'cancel', label: 'dev', environment: 'hetzner-01', folder_id: 0 })
    await openGroups()
    const row = within(group('QA')).getByRole('row', { name: /Cancel runs/ })
    expect(within(row).queryByRole('button', { name: /Edit grant/ })).not.toBeInTheDocument()
    expect(within(row).getByRole('button', { name: 'Remove grant' })).toBeInTheDocument()
  })

  it('edits an unscoped grant of a global action without scope controls', async () => {
    mockState().grants.push({ id: 95, group_id: 2, action: 'view_audit', label: '', environment: '', folder_id: 0 })
    const user = userEvent.setup()
    const form = await openEditor(user, /Edit grant View audit log/)
    expect(within(form).queryByRole('radio')).not.toBeInTheDocument()
    expect(within(form).queryByLabelText('Folder')).not.toBeInTheDocument()
    await chooseOption(user, within(form).getByLabelText('Action'), 'Manage jobs')
    await user.click(within(form).getByRole('button', { name: 'Save changes' }))
    await waitFor(() => expect(grantDeletes().map((r) => r.path)).toEqual(['/api/v1/admin/grants/95']))
    expect(grantPosts().map((r) => r.body)).toEqual([{ group_id: 2, action: 'manage_jobs' }])
  })
})
