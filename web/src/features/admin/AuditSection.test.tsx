import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { App } from '../../App'
import type { AuditEntry } from '../../api/types'
import { renderApp } from '../../test/render'
import { auditorMe, failNext, mockState, requests } from '../../test/server'

const auditRequests = () => requests.filter((request) => request.path === '/api/v1/admin/audit')

function manyEntries(count: number): AuditEntry[] {
  return Array.from({ length: count }, (_, index) => ({
    id: 100 + index,
    at: '2026-11-20T10:00:00Z',
    actor: `person${100 + index}@example.com`,
    actor_id: null,
    action: 'folder.create',
    target_type: 'folder',
    target_id: String(100 + index),
    detail: {},
  }))
}

describe('the audit log section', () => {
  it('shows what changed from the nested before and after values, in plain words', async () => {
    mockState().audit = [
      {
        id: 9,
        at: '2026-11-27T11:20:00Z',
        actor: 'dana@example.com',
        action: 'user.update',
        target_type: 'user',
        target_id: '3',
        actor_id: 1,
        detail: { email: 'omer@example.com', before: { disabled: false, group_ids: [2] }, after: { disabled: true, group_ids: [] } },
      },
    ]
    renderApp(<App />, { route: '/admin/audit', me: auditorMe })
    const row = (await screen.findByText('user.update')).closest('tr')!
    expect(row).toHaveTextContent('email omer@example.com')
    expect(row).toHaveTextContent('before: disabled false, group_ids 2; after: disabled true, group_ids none')
    expect(within(row).getByText('true')).toHaveClass('mono')
  })

  it('leaves out empty values and zero ids, keeping false and other numbers', async () => {
    mockState().audit = [
      {
        id: 10,
        at: '2026-11-27T11:20:00Z',
        actor: 'dana@example.com',
        action: 'grant.create',
        target_type: 'grant',
        target_id: '4',
        actor_id: 1,
        detail: { label: '', action: 'run', group_id: 2, folder_id: 0, environment: '' },
      },
      {
        id: 11,
        at: '2026-11-27T11:19:00Z',
        actor: 'dana@example.com',
        action: 'source.create',
        target_type: 'source',
        target_id: '5',
        actor_id: 1,
        detail: { path: null, repo: 'acme/platform', app_id: 0, installation_id: 0, retries: 0, enabled: false },
      },
      {
        id: 12,
        at: '2026-11-27T11:18:00Z',
        actor: 'dana@example.com',
        action: 'grant.update',
        target_type: 'grant',
        target_id: '6',
        actor_id: 1,
        detail: { before: { folder_id: 0, label: '', action: 'run' }, after: { folder_id: 3, label: 'x', action: 'run' } },
      },
    ]
    renderApp(<App />, { route: '/admin/audit', me: auditorMe })
    const grant = (await screen.findByText('grant.create')).closest('tr')!
    expect(grant.querySelector('.audit-detail')).toHaveTextContent(/^action run · group_id 2$/)
    const source = screen.getByText('source.create').closest('tr')!
    expect(source.querySelector('.audit-detail')).toHaveTextContent(/^repo acme\/platform · retries 0 · enabled false$/)
    const update = screen.getByText('grant.update').closest('tr')!
    expect(update.querySelector('.audit-detail')).toHaveTextContent(/^before: action run; after: folder_id 3, label x, action run$/)
  })

  it('shows an entry that has no detail at all', async () => {
    mockState().audit = [
      { id: 9, at: '2026-11-27T11:20:00Z', actor: 'system', actor_id: null, action: 'auth.logout', target_type: 'user', target_id: '3' },
    ]
    renderApp(<App />, { route: '/admin/audit', me: auditorMe })
    expect(await screen.findByText('auth.logout')).toBeInTheDocument()
  })

  it('lists entries newest first with who, what and on what', async () => {
    renderApp(<App />, { route: '/admin/audit', me: auditorMe })
    const table = await screen.findByRole('table', { name: 'Audit log' })
    const headers = within(table).getAllByRole('columnheader').map((header) => header.textContent)
    expect(headers).toEqual(['When', 'Who', 'What', 'On what'])
    const rows = within(table).getAllByRole('row').slice(1)
    expect(rows).toHaveLength(5)
    expect(within(rows[0]!).getByText('omer@example.com')).toBeInTheDocument()
    expect(within(rows[0]!).getByText('auth.login')).toBeInTheDocument()
    expect(within(rows[0]!).getByText('user 3')).toHaveClass('mono')
    expect(within(rows[1]!).getByText('dana@example.com')).toBeInTheDocument()
  })

  it('says what to expect when the log is empty', async () => {
    mockState().audit = []
    renderApp(<App />, { route: '/admin/audit', me: auditorMe })
    expect(await screen.findByText('Nothing has been recorded yet')).toBeInTheDocument()
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Load older' })).not.toBeInTheDocument()
  })

  it('loads older entries with before=<last id> and keeps the earlier ones', async () => {
    mockState().audit = manyEntries(30)
    renderApp(<App />, { route: '/admin/audit', me: auditorMe })
    const table = await screen.findByRole('table', { name: 'Audit log' })
    const firstPage = within(table).getAllByRole('row').length - 1
    expect(firstPage).toBeLessThan(30)
    expect(auditRequests()[0]?.search).not.toContain('before=')
    const lastShownId = 129 - (firstPage - 1)

    await userEvent.click(screen.getByRole('button', { name: 'Load older' }))

    await waitFor(() => expect(within(table).getAllByRole('row')).toHaveLength(31))
    expect(auditRequests()[1]?.search).toContain(`before=${lastShownId}`)
    expect(within(table).getByText('person129@example.com')).toBeInTheDocument()
    expect(within(table).getByText('person100@example.com')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Load older' })).not.toBeInTheDocument()
  })

  it('keeps the shown entries and explains when loading older ones fails', async () => {
    mockState().audit = manyEntries(30)
    renderApp(<App />, { route: '/admin/audit', me: auditorMe })
    const table = await screen.findByRole('table', { name: 'Audit log' })
    const before = within(table).getAllByRole('row').length
    failNext('GET', '/api/v1/admin/audit', 500, 'internal', 'Older entries are unavailable.')
    await userEvent.click(screen.getByRole('button', { name: 'Load older' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Older entries are unavailable.')
    expect(within(table).getAllByRole('row')).toHaveLength(before)
    expect(screen.getByRole('button', { name: 'Load older' })).toBeInTheDocument()
  })

  const bar = () => within(screen.getByRole('group', { name: 'Filter and sort' }))
  const shownActors = () => within(screen.getByRole('table', { name: 'Audit log' })).getAllByRole('row').slice(1).map((row) => within(row).getAllByRole('cell')[1]?.textContent)

  it('filters by who and on what, from the values in the log, and by a search', async () => {
    mockState().audit = manyEntries(30).map((entry, index) => ({ ...entry, actor: index % 2 === 0 ? 'even@example.com' : 'odd@example.com', target_type: index < 10 ? 'user' : 'folder' }))
    const view = renderApp(<App />, { route: '/admin/audit', me: auditorMe })
    await screen.findByRole('table', { name: 'Audit log' })
    expect(screen.getByRole('status')).toHaveTextContent('30 entries')
    await userEvent.click(bar().getByRole('button', { name: 'Who' }))
    await userEvent.click(within(screen.getByRole('dialog', { name: 'Who' })).getByRole('checkbox', { name: 'odd@example.com' }))
    await userEvent.keyboard('{Escape}')
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent('15 entries'))
    expect(new Set(shownActors())).toEqual(new Set(['odd@example.com']))
    expect(auditRequests().at(-1)?.search).toContain('actor=odd%40example.com')
    expect(view.location().search).toBe('?actor=odd%40example.com')
    await userEvent.click(bar().getByRole('button', { name: /^On what/ }))
    await userEvent.click(within(screen.getByRole('dialog', { name: 'On what' })).getByRole('checkbox', { name: 'user' }))
    await userEvent.keyboard('{Escape}')
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent('5 entries'))
    expect(auditRequests().at(-1)?.search).toContain('target_type=user')
    await userEvent.click(screen.getByRole('button', { name: 'Reset' }))
    await userEvent.type(screen.getByRole('searchbox', { name: 'Search the audit log' }), '105')
    await waitFor(() => expect(shownActors()).toHaveLength(1))
    expect(auditRequests().at(-1)?.search).toContain('q=105')
  })

  it('keeps the bar, with the error under it, when a filtered request fails, so the filter can be reset', async () => {
    mockState().audit = manyEntries(30)
    failNext('GET', '/api/v1/admin/audit', 500, 'internal', 'The log is unavailable.')
    renderApp(<App />, { route: '/admin/audit?actor=person1%40example.com', me: auditorMe })
    expect(await screen.findByText('The log is unavailable.')).toBeInTheDocument()
    expect(screen.getByRole('group', { name: 'Filter and sort' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Reset' }))
    expect(await screen.findByRole('table', { name: 'Audit log' })).toBeInTheDocument()
  })

  it('keeps the search box, and its focus, while a search that matched nothing is cleared', async () => {
    renderApp(<App />, { route: '/admin/audit', me: auditorMe })
    await screen.findByRole('table', { name: 'Audit log' })
    const box = screen.getByRole('searchbox', { name: 'Search the audit log' })
    await userEvent.type(box, 'nobody-here')
    expect(await screen.findByText('No entries match these filters')).toBeInTheDocument()
    await userEvent.clear(box)
    expect(box).toBeInTheDocument()
    expect(box).toHaveFocus()
    await waitFor(() => expect(within(screen.getByRole('table', { name: 'Audit log' })).getAllByRole('row').length).toBeGreaterThan(1))
    expect(box).toBeInTheDocument()
  })

  it('shows the filters of the address, and says so when nothing matches', async () => {
    renderApp(<App />, { route: '/admin/audit?actor=nobody%40example.com', me: auditorMe })
    expect(await screen.findByText('No entries match these filters')).toBeInTheDocument()
    expect(bar().getByRole('button', { name: /^Who/ })).toBeInTheDocument()
  })

  it('lists the oldest first on request and pages on with after, under a fitting button', async () => {
    mockState().audit = manyEntries(30)
    renderApp(<App />, { route: '/admin/audit', me: auditorMe })
    const table = await screen.findByRole('table', { name: 'Audit log' })
    await userEvent.click(within(table).getByRole('button', { name: 'When' }))
    await waitFor(() => expect(auditRequests().at(-1)?.search).toContain('dir=asc'))
    await waitFor(() => expect(within(table).getAllByRole('row')[1]).toHaveTextContent('person100@example.com'))
    expect(screen.queryByRole('button', { name: 'Load older' })).not.toBeInTheDocument()
    const firstPage = within(table).getAllByRole('row').length - 1
    await userEvent.click(screen.getByRole('button', { name: 'Load newer' }))
    await waitFor(() => expect(within(table).getAllByRole('row')).toHaveLength(31))
    expect(auditRequests().at(-1)?.search).toContain(`after=${100 + firstPage - 1}`)
    expect(auditRequests().at(-1)?.search).not.toContain('before=')
  })

})
