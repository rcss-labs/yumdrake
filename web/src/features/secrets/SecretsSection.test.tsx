import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { App } from '../../App'
import { renderApp } from '../../test/render'
import { adminMe, connectionsManagerMe, failNext, mockState, requests, secretsManagerMe, secretsViewerMe, viewerMe } from '../../test/server'

const route = '/secrets'
const goodArn = 'arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/api-AbC123'

async function openSection(me = secretsManagerMe) {
  const rendered = renderApp(<App />, { route, me })
  await screen.findByRole('table', { name: 'Secrets' })
  return rendered
}

const rowOf = (name: string) => screen.getByRole('row', { name: new RegExp(name) })
const writes = () => requests.filter((request) => request.path.startsWith('/api/v1/admin/secrets') && request.method !== 'GET')

async function fillAddForm(values: { name?: string; label?: string; arn?: string }) {
  const form = screen.getByRole('form', { name: 'Add a secret' })
  if (values.name !== undefined) await userEvent.type(within(form).getByLabelText('Name'), values.name)
  if (values.label !== undefined) await userEvent.type(within(form).getByLabelText('Label'), values.label)
  if (values.arn !== undefined) await userEvent.type(within(form).getByLabelText('ARN'), values.arn)
  return form
}

describe('the Secrets section', () => {
  it('lists label, name, ARN and when it was updated', async () => {
    await openSection()
    const row = rowOf('db_password')
    expect(within(row).getByText('Production database password')).toBeInTheDocument()
    expect(within(row).getByText('db_password')).toHaveClass('mono')
    expect(within(row).getByText(/yumdrake-jobs\/db\/password-AbC123/)).toHaveClass('mono')
    expect(screen.getByRole('columnheader', { name: 'Updated' })).toBeInTheDocument()
    expect(screen.getByRole('row', { name: /slack_webhook/ })).toBeInTheDocument()
  })

  it('filters the secrets by rotation and sorts them from the header', async () => {
    const user = userEvent.setup()
    await openSection()
    const names = () => within(screen.getByRole('table', { name: 'Secrets' })).getAllByRole('row').slice(1).map((row) => within(row).getAllByRole('cell')[1]?.textContent)
    expect(names()).toEqual(['db_password', 'slack_webhook'])
    await user.click(within(screen.getByRole('table', { name: 'Secrets' })).getByRole('button', { name: 'Name' }))
    expect(names()).toEqual(['slack_webhook', 'db_password'])
    const bar = within(screen.getByRole('group', { name: 'Filter and sort' }))
    await user.click(bar.getByRole('button', { name: 'Rotation' }))
    await user.click(within(screen.getByRole('dialog', { name: 'Rotation' })).getByRole('checkbox', { name: /^Overdue/ }))
    expect(names()).toEqual(['db_password'])
    expect(screen.getByRole('status')).toHaveTextContent('1 of 2 secrets')
  })

  it('says that only the reference is stored and where the value goes', async () => {
    await openSection()
    expect(
      screen.getByText('Yumdrake stores only the reference. Put the value in AWS Secrets Manager under yumdrake-jobs/ in account 111122223333 or in the account of an environment. A step can only use a secret of the account its task runs in.'),
    ).toBeInTheDocument()
  })

  it('says any secret name is allowed when the prefix is *, and does not check the name', async () => {
    mockState().secretsSettings = { account: '111122223333', prefix: '*' }
    await openSection()
    expect(
      screen.getByText('Yumdrake stores only the reference. Put the value in AWS Secrets Manager under any secret name in account 111122223333 or in the account of an environment. A step can only use a secret of the account its task runs in.'),
    ).toBeInTheDocument()
    const arn = 'arn:aws:secretsmanager:eu-west-1:111122223333:secret:prod/api-AbC123'
    const form = await fillAddForm({ name: 'api_key', label: 'Partner API key', arn })
    await userEvent.click(within(form).getByRole('button', { name: 'Add secret' }))
    expect(await screen.findByRole('row', { name: /api_key/ })).toBeInTheDocument()
    expect(writes()).toHaveLength(1)
  })

  it('shows an administrator the screen with its controls', async () => {
    await openSection(adminMe)
    expect(screen.getByRole('heading', { name: 'Secrets', level: 1 })).toBeInTheDocument()
    expect(screen.getByRole('form', { name: 'Add a secret' })).toBeInTheDocument()
  })

  it('shows no access and makes no secrets request for a person without view_secrets', async () => {
    renderApp(<App />, { route, me: connectionsManagerMe })
    expect(await screen.findByText('You do not have access')).toBeInTheDocument()
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(requests.filter((request) => request.path === '/api/v1/admin/secrets')).toEqual([])
  })

  it('is no longer a tab of Admin: the old address leads to the screen', async () => {
    const { location } = renderApp(<App />, { route: '/admin/secrets', me: secretsManagerMe })
    await screen.findByRole('table', { name: 'Secrets' })
    expect(location().pathname).toBe('/secrets')
    expect(screen.queryByRole('tab', { name: 'Secrets' })).not.toBeInTheDocument()
  })

  describe('with view_secrets only', () => {
    it('lists the secrets without any control to add, edit or delete', async () => {
      await openSection(secretsViewerMe)
      expect(rowOf('db_password')).toBeInTheDocument()
      expect(screen.queryByRole('form', { name: 'Add a secret' })).not.toBeInTheDocument()
      expect(screen.queryByRole('button', { name: /^Edit / })).not.toBeInTheDocument()
      expect(screen.queryByRole('button', { name: /^Delete / })).not.toBeInTheDocument()
      expect(screen.queryByRole('columnheader', { name: 'Actions' })).not.toBeInTheDocument()
      expect(writes()).toEqual([])
    })
  })

  it('shows the section to nobody else on the route either', async () => {
    renderApp(<App />, { route, me: viewerMe })
    expect(await screen.findByText('You do not have access')).toBeInTheDocument()
  })

  it('says when there are none yet', async () => {
    mockState().secrets = []
    renderApp(<App />, { route, me: secretsManagerMe })
    expect(await screen.findByText('No secrets yet.')).toBeInTheDocument()
  })

  describe('adding a secret', () => {
    it('sends name, label and ARN and shows the new row', async () => {
      await openSection()
      const form = await fillAddForm({ name: 'api_key', label: 'Partner API key', arn: goodArn })
      await userEvent.click(within(form).getByRole('button', { name: 'Add secret' }))
      expect(await screen.findByRole('row', { name: /api_key/ })).toBeInTheDocument()
      expect(writes().map((request) => [request.method, request.body])).toEqual([['POST', { name: 'api_key', label: 'Partner API key', arn: goodArn }]])
      expect(within(form).getByLabelText('Name')).toHaveValue('')
    })

    it.each([
      ['a name with capitals', { name: 'ApiKey', label: 'L', arn: goodArn }, /Name must start with a lowercase letter/],
      ['no name', { label: 'L', arn: goodArn }, /Name must start with a lowercase letter/],
      ['no label', { name: 'api_key', arn: goodArn }, 'Label is required'],
      ['a long label', { name: 'api_key', label: 'x'.repeat(201), arn: goodArn }, 'Label is at most 200 characters'],
      ['no ARN', { name: 'api_key', label: 'L' }, /ARN must be a Secrets Manager ARN/],
      [
        'an ARN outside the prefix',
        { name: 'api_key', label: 'L', arn: 'arn:aws:secretsmanager:eu-west-1:111122223333:secret:prod/api-AbC123' },
        'The secret name in the ARN must start with yumdrake-jobs/',
      ],
    ])('refuses %s without asking the server', async (_case, values, message) => {
      await openSection()
      const form = await fillAddForm(values)
      await userEvent.click(within(form).getByRole('button', { name: 'Add secret' }))
      expect(await within(form).findByText(message)).toBeInTheDocument()
      expect(writes()).toEqual([])
    })

    it('lets the server accept the account of an environment and refuse any other', async () => {
      await openSection()
      let form = await fillAddForm({ name: 'env_key', label: 'L', arn: 'arn:aws:secretsmanager:eu-west-1:222222222222:secret:yumdrake-jobs/api-AbC123' })
      await userEvent.click(within(form).getByRole('button', { name: 'Add secret' }))
      expect(await screen.findByRole('row', { name: /env_key/ })).toBeInTheDocument()
      form = await fillAddForm({ name: 'other_key', label: 'L', arn: 'arn:aws:secretsmanager:eu-west-1:999999999999:secret:yumdrake-jobs/api-AbC123' })
      await userEvent.click(within(form).getByRole('button', { name: 'Add secret' }))
      expect(await within(form).findByText(/arn must be in AWS account 111122223333, the account Yumdrake runs in, or in an account of the inventory/)).toBeInTheDocument()
    })

    it('shows the server answer for a name that is taken', async () => {
      await openSection()
      const form = await fillAddForm({ name: 'db_password', label: 'Another', arn: goodArn })
      await userEvent.click(within(form).getByRole('button', { name: 'Add secret' }))
      expect(await within(form).findByText('a secret with that name already exists')).toBeInTheDocument()
      expect(mockState().secrets).toHaveLength(2)
    })

    it('cannot add while the server has no account, and says what to set', async () => {
      mockState().secretsSettings = { account: '', prefix: 'yumdrake-jobs/' }
      await openSection()
      expect(screen.getByText(/YUMDRAKE_SECRETS_ACCOUNT/)).toBeInTheDocument()
      expect(within(screen.getByRole('form', { name: 'Add a secret' })).getByRole('button', { name: 'Add secret' })).toBeDisabled()
    })
  })

  describe('editing a secret', () => {
    async function openEdit(name: string) {
      await openSection()
      await userEvent.click(screen.getByRole('button', { name: `Edit ${name}` }))
      return screen.getByRole('form', { name: `Edit ${name}` })
    }

    it('changes the label and the ARN and leaves the name read-only', async () => {
      const form = await openEdit('db_password')
      expect(within(form).getByLabelText('Name')).toHaveAttribute('readonly')
      expect(within(form).getByLabelText('Name')).toHaveValue('db_password')
      const label = within(form).getByLabelText('Label')
      await userEvent.clear(label)
      await userEvent.type(label, 'Primary database')
      await userEvent.click(within(form).getByRole('button', { name: 'Save changes' }))
      await waitFor(() => expect(screen.queryByRole('form', { name: 'Edit db_password' })).not.toBeInTheDocument())
      expect(within(rowOf('db_password')).getByText('Primary database')).toBeInTheDocument()
      expect(writes().map((request) => [request.method, request.path, request.body])).toEqual([
        [
          'PATCH',
          '/api/v1/admin/secrets/1',
          {
            label: 'Primary database',
            arn: 'arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/db/password-AbC123',
            rotate_by: '2026-12-01',
            owner: '#team-payments',
          },
        ],
      ])
    })

    it('refuses an empty label', async () => {
      const form = await openEdit('db_password')
      await userEvent.clear(within(form).getByLabelText('Label'))
      await userEvent.click(within(form).getByRole('button', { name: 'Save changes' }))
      expect(await within(form).findByText('Label is required')).toBeInTheDocument()
      expect(writes()).toEqual([])
    })

    it('shows a failure of the server and keeps the form open', async () => {
      const form = await openEdit('db_password')
      failNext('PATCH', '/api/v1/admin/secrets/1', 500, 'internal', 'internal error')
      await userEvent.click(within(form).getByRole('button', { name: 'Save changes' }))
      expect(await within(form).findByText('internal error')).toBeInTheDocument()
    })

    it('closes without saving on Cancel', async () => {
      const form = await openEdit('db_password')
      await userEvent.click(within(form).getByRole('button', { name: 'Cancel' }))
      expect(screen.queryByRole('form', { name: 'Edit db_password' })).not.toBeInTheDocument()
      expect(writes()).toEqual([])
    })
  })

  describe('rotation, owners and overdue', () => {
    beforeEach(() => {
      vi.useFakeTimers({ toFake: ['Date'] })
      vi.setSystemTime(new Date('2026-12-12T12:00:00Z'))
    })
    afterEach(() => {
      vi.useRealTimers()
    })

    it('shows the age of the value and unknown for an older reference', async () => {
      await openSection()
      expect(within(rowOf('db_password')).getByText('22 days ago')).toBeInTheDocument()
      expect(within(screen.getByRole('row', { name: /slack_webhook/ })).getByText('unknown')).toBeInTheDocument()
    })

    it('marks an overdue secret and shows its owner', async () => {
      await openSection()
      const row = rowOf('db_password')
      expect(within(row).getByText('Overdue')).toHaveClass('secrets-overdue')
      expect(within(row).getByText('2026-12-01')).toBeInTheDocument()
      expect(within(row).getByText('Owner #team-payments')).toBeInTheDocument()
    })

    it('sets a rotate-by date and an owner when adding a secret', async () => {
      await openSection()
      const form = await fillAddForm({ name: 'api_key', label: 'Partner API key', arn: goodArn })
      await userEvent.type(within(form).getByLabelText('Rotate by'), '2027-03-01')
      await userEvent.type(within(form).getByLabelText('Owner'), '#team-payments')
      await userEvent.click(within(form).getByRole('button', { name: 'Add secret' }))
      const row = await screen.findByRole('row', { name: /api_key/ })
      expect(within(row).getByText('2027-03-01')).toBeInTheDocument()
      expect(within(row).getByText('Owner #team-payments')).toBeInTheDocument()
      expect(writes().map((request) => [request.method, request.body])).toEqual([
        ['POST', { name: 'api_key', label: 'Partner API key', arn: goodArn, rotate_by: '2027-03-01', owner: '#team-payments' }],
      ])
    })

    it('refuses an owner that is not a Slack channel or member ID', async () => {
      await openSection()
      const form = await fillAddForm({ name: 'api_key', label: 'Partner API key', arn: goodArn })
      await userEvent.type(within(form).getByLabelText('Owner'), 'team payments')
      await userEvent.click(within(form).getByRole('button', { name: 'Add secret' }))
      expect(
        await within(form).findByText('Owner must be a Slack channel like #team-payments or a Slack member ID'),
      ).toBeInTheDocument()
      expect(writes()).toEqual([])
    })

    it('clears the owner when editing', async () => {
      await openSection()
      await userEvent.click(screen.getByRole('button', { name: 'Edit db_password' }))
      const form = screen.getByRole('form', { name: 'Edit db_password' })
      await userEvent.clear(within(form).getByLabelText('Owner'))
      await userEvent.click(within(form).getByRole('button', { name: 'Save changes' }))
      await waitFor(() => expect(screen.queryByRole('form', { name: 'Edit db_password' })).not.toBeInTheDocument())
      expect(within(rowOf('db_password')).queryByText(/^Owner /)).not.toBeInTheDocument()
      expect(writes().map((request) => request.body)).toEqual([
        {
          label: 'Production database password',
          arn: 'arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/db/password-AbC123',
          rotate_by: '2026-12-01',
          owner: '',
        },
      ])
    })

    it('marks a secret rotated after confirming', async () => {
      await openSection()
      await userEvent.click(screen.getByRole('button', { name: 'Mark db_password rotated' }))
      const dialog = await screen.findByRole('dialog')
      expect(within(dialog).getByText('Mark db_password rotated?')).toBeInTheDocument()
      expect(
        within(dialog).getByText(
          'Records now as when the value last changed. Do this after you change the value in AWS Secrets Manager. A rotate-by date that has passed is cleared; set the next one with Edit.',
        ),
      ).toBeInTheDocument()
      expect(writes()).toEqual([])
      await userEvent.click(within(dialog).getByRole('button', { name: 'Mark rotated' }))
      await waitFor(() => expect(within(rowOf('db_password')).getByText('today')).toBeInTheDocument())
      expect(writes().map((request) => [request.method, request.path, request.body])).toEqual([
        ['PATCH', '/api/v1/admin/secrets/1', { rotated: true }],
      ])
    })

    it('marking an overdue secret rotated clears its rotate-by date', async () => {
      await openSection()
      await userEvent.click(screen.getByRole('button', { name: 'Mark db_password rotated' }))
      const dialog = await screen.findByRole('dialog')
      await userEvent.click(within(dialog).getByRole('button', { name: 'Mark rotated' }))
      await waitFor(() => expect(within(rowOf('db_password')).getByText('today')).toBeInTheDocument())
      expect(within(rowOf('db_password')).queryByText('Overdue')).not.toBeInTheDocument()
      expect(within(rowOf('db_password')).queryByText('2026-12-01')).not.toBeInTheDocument()
    })

    it('a viewer sees age and rotate-by but no Mark rotated button', async () => {
      await openSection(secretsViewerMe)
      const row = rowOf('db_password')
      expect(within(row).getByText('2026-12-01')).toBeInTheDocument()
      expect(within(row).getByText('Overdue')).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: /^Mark / })).not.toBeInTheDocument()
    })
  })

  describe('deleting a secret', () => {
    it('asks first and deletes after the confirmation', async () => {
      await openSection()
      await userEvent.click(screen.getByRole('button', { name: 'Delete db_password' }))
      const dialog = await screen.findByRole('dialog')
      expect(within(dialog).getByText('Delete db_password?')).toBeInTheDocument()
      expect(writes()).toEqual([])
      await userEvent.click(within(dialog).getByRole('button', { name: 'Delete secret' }))
      await waitFor(() => expect(screen.queryByRole('row', { name: /db_password/ })).not.toBeInTheDocument())
      expect(writes().map((request) => [request.method, request.path])).toEqual([['DELETE', '/api/v1/admin/secrets/1']])
    })

    it('keeps the secret when the person goes back', async () => {
      await openSection()
      await userEvent.click(screen.getByRole('button', { name: 'Delete db_password' }))
      await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Go back' }))
      expect(writes()).toEqual([])
      expect(screen.getByRole('row', { name: /db_password/ })).toBeInTheDocument()
    })

    it('shows why a delete failed', async () => {
      await openSection()
      failNext('DELETE', '/api/v1/admin/secrets/1', 500, 'internal', 'internal error')
      await userEvent.click(screen.getByRole('button', { name: 'Delete db_password' }))
      await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete secret' }))
      expect(await screen.findByText('internal error')).toBeInTheDocument()
    })
  })
})
