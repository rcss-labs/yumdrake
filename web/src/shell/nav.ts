import type { Action, Me } from '../api/types'
import { canSomewhere } from '../auth/permissions'
import type { IconName } from '../ui'

// The sidebar's pages, shared with the command palette so both offer the same places to the same people.
export interface NavItem {
  to: string
  label: string
  icon: IconName
  /** Shown only to a person who holds this action (an administrator holds all). */
  action?: Action
}

// Groups are separated by a gap, as in the mockup.
export const navGroups: NavItem[][] = [
  [
    { to: '/', label: 'Overview', icon: 'overview' },
    { to: '/step-health', label: 'Step health', icon: 'runs' },
    { to: '/jobs', label: 'Jobs', icon: 'jobs' },
    { to: '/runs', label: 'Runs', icon: 'runs' },
    { to: '/queue', label: 'Queue', icon: 'queue' },
    { to: '/approvals', label: 'Approvals', icon: 'approvals' },
    { to: '/schedules', label: 'Schedules', icon: 'schedule' },
    { to: '/freezes', label: 'Freezes', icon: 'freeze' },
    { to: '/calendar', label: 'Calendar', icon: 'calendar' },
  ],
  [
    { to: '/inventory', label: 'Inventory', icon: 'inventory', action: 'view_inventory' },
    { to: '/secrets', label: 'Secrets', icon: 'secrets', action: 'view_secrets' },
  ],
  [
    { to: '/cli', label: 'CLI', icon: 'cli' },
    { to: '/how-to', label: 'How-to', icon: 'howto' },
    { to: '/reference', label: 'Steps and blocks', icon: 'reference' },
  ],
]

export const adminItem: NavItem = { to: '/admin', label: 'Admin', icon: 'admin' }

export function seesAdmin(me: Me): boolean {
  return (
    me.admin ||
    canSomewhere(me, 'manage_connections') ||
    canSomewhere(me, 'manage_access') ||
    canSomewhere(me, 'view_audit')
  )
}
