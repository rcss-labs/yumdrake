import type { Action } from '../../api/types'

// The permission rule (Plan 3): these actions apply everywhere and take no scope.
export const GLOBAL_ACTIONS: readonly Action[] = [
  'manage_jobs',
  'manage_connections',
  'manage_access',
  'manage_secrets',
  'view_audit',
  'view_inventory',
  'manage_inventory',
  'view_secrets',
]
// Scoped by label or environment like run, but never by folder: a freeze belongs to an environment.
export const FOLDERLESS_ACTIONS: readonly Action[] = ['freeze', 'lift_freeze']
// "view" is always allowed to everyone, so it is never granted.
export const GRANTABLE_ACTIONS: readonly Action[] = [
  'view_logs',
  'run',
  'cancel',
  'approve',
  'restore',
  'manage_schedules',
  'use_assistant',
  ...FOLDERLESS_ACTIONS,
  ...GLOBAL_ACTIONS,
]

export const ACTION_WORDS: Record<Action, string> = {
  view: 'View',
  view_logs: 'View logs',
  run: 'Run jobs',
  cancel: 'Cancel runs',
  approve: 'Approve runs',
  restore: 'Restore versions',
  manage_schedules: 'Manage schedules',
  manage_jobs: 'Manage jobs',
  manage_connections: 'Manage connections',
  manage_access: 'Manage access',
  manage_secrets: 'Manage secrets',
  view_inventory: 'View inventory',
  manage_inventory: 'Manage inventory',
  view_secrets: 'View secrets',
  view_audit: 'View audit log',
  freeze: 'Freeze deployments',
  lift_freeze: 'Lift freezes',
  use_assistant: 'Use the assistant',
}

export const isGlobal = (action: Action) => GLOBAL_ACTIONS.includes(action)
