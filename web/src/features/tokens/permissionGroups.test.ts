import { describe, expect, it } from 'vitest'
import type { Action, Grant } from '../../api/types'
import { GRANTABLE_ACTIONS } from '../admin/grantWords'
import { availablePresets, describeToken, groupRows, permissionGroupOf, permissionsToSend, presetGrants, PRESETS } from './permissionGroups'
import { defaultPermissions } from './permissionChoices'

const unscoped = (action: string): Grant => ({
  action: action as Action,
  label: '',
  environment: '',
  folder_id: 0,
})

describe('permissionGroupOf', () => {
  it('puts view_* in Look, manage_* in Administer except manage_schedules, and the rest in Operate', () => {
    expect(permissionGroupOf('view_logs')).toBe('look')
    expect(permissionGroupOf('manage_access')).toBe('administer')
    expect(permissionGroupOf('manage_schedules')).toBe('operate')
    expect(permissionGroupOf('run')).toBe('operate')
    expect(permissionGroupOf('freeze')).toBe('operate')
  })

  it('places an action it has never heard of by the same rule', () => {
    expect(permissionGroupOf('view_something' as Action)).toBe('look')
    expect(permissionGroupOf('manage_something' as Action)).toBe('administer')
    expect(permissionGroupOf('do_something' as Action)).toBe('operate')
  })
})

describe('groupRows', () => {
  it('orders groups Look, Operate, Administer and rows by GRANTABLE_ACTIONS, with unknown actions last in their group', () => {
    const rows = [...GRANTABLE_ACTIONS].reverse().map(unscoped)
    rows.push(unscoped('view_something'), unscoped('manage_something'))
    const groups = groupRows(rows)
    expect(groups.map((group) => group.group.id)).toEqual(['look', 'operate', 'administer'])
    for (const { group, rows: inGroup } of groups) {
      const known = GRANTABLE_ACTIONS.filter((action) => permissionGroupOf(action) === group.id)
      const expected = known.map(String)
      if (group.id === 'look') expected.push('view_something')
      if (group.id === 'administer') expected.push('manage_something')
      expect(inGroup.map((row) => row.action)).toEqual(expected)
    }
  })

  it('leaves out a group with no options', () => {
    expect(groupRows([unscoped('run')]).map((group) => group.group.id)).toEqual(['operate'])
  })
})

describe('presets', () => {
  const rows = [
    unscoped('view_logs'),
    { ...unscoped('run'), label: 'dev' },
    { ...unscoped('run'), label: 'prod' },
    unscoped('manage_access'),
  ]

  it('ticks only offered options, every scope of an action', () => {
    const runAndCancel = PRESETS.find((preset) => preset.label === 'Run and cancel')!
    expect(presetGrants(runAndCancel, rows).map((grant) => `${grant.action}|${grant.label}`)).toEqual(['view_logs|', 'run|dev', 'run|prod'])
    expect(presetGrants(PRESETS[0]!, rows)).toEqual([])
  })

  it('hides a preset whose actions are all unavailable, but never View only', () => {
    const labels = availablePresets([unscoped('manage_access')]).map((preset) => preset.label)
    expect(labels).toEqual(['View only'])
    expect(availablePresets(rows).map((preset) => preset.label)).toEqual(['View only', 'Watch runs and logs', 'Run and cancel'])
  })
})

describe('permissionsToSend', () => {
  const held = [unscoped('run'), unscoped('view_logs'), unscoped('manage_access')]

  it('drops Operate ticks under read only and keeps the rest', () => {
    const sent = permissionsToSend({
      ...defaultPermissions(),
      read_only: true,
      grants: held,
    })
    expect(sent.grants.map((grant) => grant.action)).toEqual(['view_logs', 'manage_access'])
  })

  it('sends no grants for full access', () => {
    expect(permissionsToSend({ access: 'full', read_only: false, grants: held }).grants).toEqual([])
  })

  it('sends every tick otherwise', () => {
    expect(permissionsToSend({ ...defaultPermissions(), grants: held }).grants).toEqual(held)
  })
})

describe('describeToken', () => {
  const rows = [unscoped('view_logs'), unscoped('run'), unscoped('manage_access')]
  const limited = (grants: Grant[], readOnly = false) => describeToken({ access: 'limited', read_only: readOnly, grants }, rows, [])

  it('describes full access, with and without read only', () => {
    const full = describeToken({ access: 'full', read_only: false, grants: [] }, rows, [])
    expect(full.verdict).toBe('Can do everything you can do.')
    expect(full.warning).toMatch(/acts as you/)
    const fullReadOnly = describeToken({ access: 'full', read_only: true, grants: [] }, rows, [])
    expect(fullReadOnly.verdict).toBe('Can see everything you can see, and change nothing.')
    expect(fullReadOnly.warning).toBe('')
  })

  it('describes a limited token with nothing ticked', () => {
    const none = limited([])
    expect(none.verdict).toBe('Can only view the basic lists.')
    expect(none.items.map((item) => item.text)).toEqual(['Jobs, runs, queue, approvals, schedules and freezes', 'No logs, no changes'])
  })

  it('lists what is ticked, marking manage_* as view only under read only and skipping disabled Operate ticks', () => {
    const open = limited([unscoped('run'), unscoped('view_logs')])
    expect(open.verdict).toBe('Can do only what is ticked.')
    expect(open.items.map((item) => item.text)).toEqual(['The basic lists', 'View logs', 'Run jobs'])
    const readOnly = limited([unscoped('run'), unscoped('view_logs'), unscoped('manage_access')], true)
    expect(readOnly.verdict).toBe('Can look at what is ticked, and change nothing.')
    expect(readOnly.items.map((item) => item.text)).toEqual([
      'The basic lists',
      'View logs',
      'Manage access (view only)',
      'Every change is refused',
    ])
  })

  it('says every change is refused for a read only limited token with nothing ticked', () => {
    expect(limited([], true).items.map((item) => item.text)).toContain('Every change is refused')
  })
})
