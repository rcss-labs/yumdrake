import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { describe, expect, it } from 'vitest'
import type { Action, Grant, TokenPermissions as Permissions } from '../../api/types'
import { GRANTABLE_ACTIONS } from '../admin/grantWords'
import { defaultPermissions } from './permissionChoices'
import { permissionsToSend } from './permissionGroups'
import { TokenPermissions } from './TokenPermissions'

const grant = (action: Action, scope: Partial<Grant> = {}): Grant => ({ action, label: '', environment: '', folder_id: 0, ...scope })
const run = grant('run', { label: 'dev' })
const approve = grant('approve', { environment: 'prod-01' })

function Harness({
  initial,
  options,
  onChange = () => undefined,
}: {
  initial?: Permissions
  options: Grant[]
  onChange?: (value: Permissions) => void
}) {
  const [value, setValue] = useState(initial ?? defaultPermissions())
  return (
    <TokenPermissions
      value={value}
      options={options}
      folders={[]}
      actions={<span>actions slot</span>}
      onChange={(next) => {
        setValue(next)
        onChange(next)
      }}
    />
  )
}

const everyAction = GRANTABLE_ACTIONS.map((action) => grant(action))
const groupNamed = (title: string) => screen.getByRole('group', { name: title })

describe('the token permissions picker', () => {
  it('lists held grants that are not among the options, ticked', () => {
    render(<Harness initial={{ ...defaultPermissions(), grants: [approve] }} options={[run]} />)
    expect(screen.getByRole('checkbox', { name: 'Approve runs — Environment prod-01' })).toBeChecked()
    expect(screen.getByRole('checkbox', { name: 'Run jobs — Label dev' })).not.toBeChecked()
  })

  it('keeps the ticks when switching to full access, but a full token sends no grants', async () => {
    let latest = defaultPermissions()
    render(<Harness initial={{ ...defaultPermissions(), grants: [run] }} options={[run]} onChange={(value) => (latest = value)} />)
    await userEvent.click(screen.getByRole('radio', { name: /^Full access/ }))
    expect(latest.access).toBe('full')
    expect(permissionsToSend(latest)).toEqual({ access: 'full', read_only: false, grants: [] })
    expect(screen.queryByRole('group', { name: 'Operate' })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('radio', { name: /^Limited/ }))
    expect(screen.getByRole('checkbox', { name: 'Run jobs — Label dev' })).toBeChecked()
  })

  it('shows the options in the groups Look, Operate, Administer, and no group without options', () => {
    const { unmount } = render(<Harness options={everyAction} />)
    expect(within(groupNamed('Look')).getByRole('checkbox', { name: 'View logs' })).toBeInTheDocument()
    expect(within(groupNamed('Operate')).getByRole('checkbox', { name: 'Run jobs' })).toBeInTheDocument()
    expect(within(groupNamed('Operate')).getByRole('checkbox', { name: 'Manage schedules' })).toBeInTheDocument()
    expect(within(groupNamed('Administer')).getByRole('checkbox', { name: 'Manage access' })).toBeInTheDocument()
    expect(screen.getAllByRole('checkbox', { name: /^(?!Read only)/ })).toHaveLength(GRANTABLE_ACTIONS.length)
    unmount()
    render(<Harness options={[grant('run')]} />)
    expect(screen.queryByRole('group', { name: 'Look' })).not.toBeInTheDocument()
    expect(screen.queryByRole('group', { name: 'Administer' })).not.toBeInTheDocument()
  })

  it('ticks and clears a whole group with All and None, leaving the others alone', async () => {
    render(<Harness options={everyAction} />)
    await userEvent.click(within(groupNamed('Administer')).getByRole('checkbox', { name: 'Manage access' }))
    await userEvent.click(within(groupNamed('Look')).getByRole('button', { name: /^All/ }))
    for (const box of within(groupNamed('Look')).getAllByRole('checkbox')) expect(box).toBeChecked()
    expect(within(groupNamed('Administer')).getByRole('checkbox', { name: 'Manage access' })).toBeChecked()
    await userEvent.click(within(groupNamed('Look')).getByRole('button', { name: /^None/ }))
    for (const box of within(groupNamed('Look')).getAllByRole('checkbox')) expect(box).not.toBeChecked()
    expect(within(groupNamed('Administer')).getByRole('checkbox', { name: 'Manage access' })).toBeChecked()
  })

  it('greys out Operate under Read only, keeps Administer enabled, and restores Operate ticks afterwards', async () => {
    let latest = defaultPermissions()
    render(<Harness options={everyAction} onChange={(value) => (latest = value)} />)
    await userEvent.click(within(groupNamed('Operate')).getByRole('checkbox', { name: 'Run jobs' }))
    await userEvent.click(within(groupNamed('Administer')).getByRole('checkbox', { name: 'Manage access' }))
    await userEvent.click(screen.getByRole('checkbox', { name: 'Read only' }))

    const operate = groupNamed('Operate')
    expect(within(operate).getByText('Not available with Read only: these only make changes')).toBeInTheDocument()
    for (const control of within(operate).getAllByRole('checkbox')) expect(control).toBeDisabled()
    for (const control of within(operate).getAllByRole('button')) expect(control).toBeDisabled()
    const administer = groupNamed('Administer')
    expect(within(administer).getByText('With Read only: open these screens, change nothing')).toBeInTheDocument()
    expect(within(administer).getByRole('checkbox', { name: 'Manage access' })).toBeEnabled()
    expect(permissionsToSend(latest).grants.map((sent) => sent.action)).toEqual(['manage_access'])

    await userEvent.click(screen.getByRole('checkbox', { name: 'Read only' }))
    expect(within(groupNamed('Operate')).getByRole('checkbox', { name: 'Run jobs' })).toBeChecked()
    expect(
      permissionsToSend(latest)
        .grants.map((sent) => sent.action)
        .sort(),
    ).toEqual(['manage_access', 'run'])
  })

  it('starts from a preset, ticking every scope of an offered action and hiding presets nobody can use', async () => {
    const prod = grant('run', { label: 'prod' })
    render(<Harness options={[run, prod, grant('view_logs'), grant('manage_access')]} />)
    await userEvent.click(screen.getByRole('button', { name: 'Run and cancel' }))
    expect(screen.getByRole('checkbox', { name: 'Run jobs — Label dev' })).toBeChecked()
    expect(screen.getByRole('checkbox', { name: 'Run jobs — Label prod' })).toBeChecked()
    expect(screen.getByRole('checkbox', { name: 'View logs' })).toBeChecked()
    expect(screen.getByRole('checkbox', { name: 'Manage access' })).not.toBeChecked()
    await userEvent.click(screen.getByRole('button', { name: 'View only' }))
    for (const box of screen.getAllByRole('checkbox', { name: /^(?!Read only)/ })) expect(box).not.toBeChecked()
  })

  it('hides presets whose actions are not on offer', () => {
    render(<Harness options={[grant('manage_access')]} />)
    expect(screen.getByRole('button', { name: 'View only' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Run and cancel' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Watch runs and logs' })).not.toBeInTheDocument()
  })

  it('shows a scope only when it is specific, and says "any environment" once', () => {
    render(<Harness options={[grant('run'), grant('cancel'), grant('manage_access')]} />)
    expect(screen.queryByText('Any environment')).not.toBeInTheDocument()
    expect(screen.getAllByText(/any environment/i)).toHaveLength(1)
    expect(screen.getByRole('checkbox', { name: 'Run jobs' })).toBeInTheDocument()
  })

  it('shows a specific scope on its own line and does not claim any environment', () => {
    render(<Harness options={[run, approve]} />)
    expect(screen.getByText('Label dev')).toBeInTheDocument()
    expect(screen.getByText('Environment prod-01')).toBeInTheDocument()
    expect(screen.queryByText(/any environment/i)).not.toBeInTheDocument()
  })

  it('keeps accessible names unique when an action is offered with several scopes', () => {
    render(<Harness options={[grant('run'), run]} />)
    expect(screen.getByRole('checkbox', { name: 'Run jobs — Any environment' })).toBeInTheDocument()
    expect(screen.getByRole('checkbox', { name: 'Run jobs — Label dev' })).toBeInTheDocument()
  })

  it('says a person with nothing to give can only view', () => {
    render(<Harness options={[]} />)
    expect(screen.getByText('You have no permissions to give, so a limited token can only view.')).toBeInTheDocument()
  })

  it('renders the actions slot inside the summary', () => {
    render(<Harness options={[run]} />)
    expect(screen.getByText('actions slot')).toBeInTheDocument()
  })

  describe('the summary', () => {
    const summary = () => screen.getByText('This token').parentElement!

    it('is a polite live region', () => {
      render(<Harness options={[run]} />)
      expect(summary()).toHaveAttribute('aria-live', 'polite')
    })

    it('follows the four cases', async () => {
      render(<Harness options={[run, grant('manage_access')]} />)
      expect(summary()).toHaveTextContent('Can only view the basic lists.')
      await userEvent.click(screen.getByRole('checkbox', { name: 'Run jobs — Label dev' }))
      expect(summary()).toHaveTextContent('Can do only what is ticked.')
      expect(summary()).toHaveTextContent('Run jobs')
      await userEvent.click(screen.getByRole('checkbox', { name: 'Manage access' }))
      expect(summary()).toHaveTextContent('Manage access')
      await userEvent.click(screen.getByRole('checkbox', { name: 'Read only' }))
      expect(summary()).toHaveTextContent('Manage access (view only)')
      expect(summary()).toHaveTextContent('Can look at what is ticked, and change nothing.')
      expect(summary()).toHaveTextContent('Every change is refused')
      expect(summary()).not.toHaveTextContent('Run jobs')
      await userEvent.click(screen.getByRole('radio', { name: /^Full access/ }))
      expect(summary()).toHaveTextContent('Can see everything you can see, and change nothing.')
      await userEvent.click(screen.getByRole('checkbox', { name: 'Read only' }))
      expect(summary()).toHaveTextContent('Can do everything you can do.')
      expect(summary()).toHaveTextContent(
        'Anyone holding this token acts as you, admin actions included. Prefer Limited for agents and pipelines.',
      )
    })
  })
})
