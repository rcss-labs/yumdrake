import type { Action, Folder, Grant, TokenPermissions } from '../../api/types'
import { ACTION_WORDS, GRANTABLE_ACTIONS } from '../admin/grantWords'
import { grantKey, specificScope } from './permissionChoices'

export type PermissionGroupId = 'look' | 'operate' | 'administer'

export interface PermissionGroup {
  id: PermissionGroupId
  title: string
  hint: string
}

export const PERMISSION_GROUPS: readonly PermissionGroup[] = [
  { id: 'look', title: 'Look', hint: 'See more than the basic lists' },
  { id: 'operate', title: 'Operate', hint: 'Start and steer deployments' },
  { id: 'administer', title: 'Administer', hint: 'Set up Yumdrake itself' },
]

/** Placed by rule, not by a table, so an action a fork adds still lands somewhere sensible. */
export function permissionGroupOf(action: Action): PermissionGroupId {
  if (action.startsWith('view_')) {
    return 'look'
  }
  if (action.startsWith('manage_') && action !== 'manage_schedules') {
    return 'administer'
  }
  return 'operate'
}

/** Operate only makes changes, so a read only token cannot use it. */
export const isOffUnderReadOnly = (group: PermissionGroupId): boolean => group === 'operate'

export function groupHint(group: PermissionGroup, readOnly: boolean): string {
  if (readOnly && isOffUnderReadOnly(group.id)) {
    return 'Not available with Read only: these only make changes'
  }
  if (readOnly && group.id === 'administer') {
    return 'With Read only: open these screens, change nothing'
  }
  return group.hint
}

const actionRank = (action: Action): number => {
  const rank = GRANTABLE_ACTIONS.indexOf(action)
  return rank === -1 ? GRANTABLE_ACTIONS.length : rank
}

/** The rows split into their groups, in group order, each in GRANTABLE_ACTIONS order. A group with no rows is left out. */
export function groupRows(rows: Grant[]): { group: PermissionGroup; rows: Grant[] }[] {
  return PERMISSION_GROUPS.map((group) => ({
    group,
    rows: rows.filter((row) => permissionGroupOf(row.action) === group.id).sort((a, b) => actionRank(a.action) - actionRank(b.action)),
  })).filter((entry) => entry.rows.length > 0)
}

export interface Preset {
  id: string
  label: string
  actions: readonly string[]
}

export const PRESETS: readonly Preset[] = [
  { id: 'view-only', label: 'View only', actions: [] },
  {
    id: 'watch',
    label: 'Watch runs and logs',
    actions: ['view_logs', 'view_status'],
  },
  {
    id: 'run-and-cancel',
    label: 'Run and cancel',
    actions: ['view_logs', 'view_status', 'run', 'cancel'],
  },
]

/** View only always; the others only when this person can give at least one of their actions. */
export const availablePresets = (rows: Grant[]): Preset[] =>
  PRESETS.filter((preset) => preset.actions.length === 0 || rows.some((row) => preset.actions.includes(row.action)))

export const presetGrants = (preset: Preset, rows: Grant[]): Grant[] => rows.filter((row) => preset.actions.includes(row.action))

/** What goes in a request: a full token holds no grants, and a read only one never holds the Operate group's. */
export function permissionsToSend(value: TokenPermissions): TokenPermissions {
  if (value.access === 'full') {
    return { ...value, grants: [] }
  }
  if (value.read_only) {
    return {
      ...value,
      grants: value.grants.filter((grant) => !isOffUnderReadOnly(permissionGroupOf(grant.action))),
    }
  }
  return value
}

export interface TokenDescription {
  verdict: string
  items: { text: string; yes: boolean }[]
  warning: string
}

/** The plain-words summary of what a token will be able to do. `rows` are every option shown, in any order. */
export function describeToken(value: TokenPermissions, rows: Grant[], folders: Folder[]): TokenDescription {
  const full = value.access === 'full'
  const { read_only: readOnly } = value
  const sent = new Set(permissionsToSend(value).grants.map(grantKey))
  const ticked = groupRows(rows)
    .flatMap((entry) => entry.rows)
    .filter((row) => sent.has(grantKey(row)))
  const items: TokenDescription['items'] = []
  let verdict: string
  let warning = ''

  if (full && readOnly) {
    verdict = 'Can see everything you can see, and change nothing.'
  } else if (full) {
    verdict = 'Can do everything you can do.'
    warning = 'Anyone holding this token acts as you, admin actions included. Prefer Limited for agents and pipelines.'
  } else if (ticked.length === 0) {
    verdict = 'Can only view the basic lists.'
    items.push(
      {
        text: 'Jobs, runs, queue, approvals, schedules and freezes',
        yes: true,
      },
      { text: 'No logs, no changes', yes: false },
    )
  } else {
    verdict = readOnly ? 'Can look at what is ticked, and change nothing.' : 'Can do only what is ticked.'
    items.push({ text: 'The basic lists', yes: true })
    for (const row of ticked) {
      const scope = specificScope(row, folders)
      const view = readOnly && row.action.startsWith('manage_') ? ' (view only)' : ''
      items.push({
        text: `${ACTION_WORDS[row.action]}${scope === '' ? '' : ` (${scope})`}${view}`,
        yes: true,
      })
    }
  }
  if (!full && readOnly) {
    items.push({ text: 'Every change is refused', yes: false })
  }
  return { verdict, items, warning }
}
