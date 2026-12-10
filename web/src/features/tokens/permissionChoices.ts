import type { ApiToken, Folder, Grant, Me, TokenPermissions } from '../../api/types'
import { ACTION_WORDS, GRANTABLE_ACTIONS, isGlobal } from '../admin/grantWords'
import { folderText } from '../jobs/folderPaths'

/** A new token: limited, able to change things, and holding nothing, so it can only view until something is ticked. */
export const defaultPermissions = (): TokenPermissions => ({ access: 'limited', read_only: false, grants: [] })

export const grantKey = (grant: Grant): string => `${grant.action}|${grant.label}|${grant.environment}|${grant.folder_id}`

const everyAction = (): Grant[] => GRANTABLE_ACTIONS.map((action) => ({ action, label: '', environment: '', folder_id: 0 }))

/**
 * What a token may be given. An administrator, and any service account, can be given every action unscoped;
 * anyone else only the grants they hold. "view" is never offered: every token can view.
 */
export function grantOptions(me: Me | undefined, forServiceAccount: boolean): Grant[] {
  if (forServiceAccount || me === undefined || me.admin) {
    return everyAction()
  }
  const seen = new Set<string>()
  return me.grants.filter((grant) => {
    const key = grantKey(grant)
    if (grant.action === 'view' || seen.has(key)) {
      return false
    }
    seen.add(key)
    return true
  })
}

/** The options plus the grants the token holds that are not among them, so editing never drops one unseen. */
export function optionsWithHeld(options: Grant[], held: Grant[]): Grant[] {
  const known = new Set(options.map(grantKey))
  return [...options, ...held.filter((grant) => !known.has(grantKey(grant)))]
}

function folderName(grant: Grant, folders: Folder[]): string {
  const folder = folders.find((candidate) => candidate.id === grant.folder_id)
  return folder ? folderText(folder) : `folder ${grant.folder_id}`
}

function scopeParts(grant: Grant, folders: Folder[]): string[] {
  return [grant.label, grant.environment, grant.folder_id !== 0 ? folderName(grant, folders) : ''].filter((part) => part !== '')
}

export const ANY_ENVIRONMENT = 'Any environment'

/** The scope as the admin Access screens word it. Empty for an action that takes no scope. */
export function grantScope(grant: Grant, folders: Folder[]): string {
  if (isGlobal(grant.action)) {
    return ''
  }
  const parts = [
    grant.label ? `Label ${grant.label}` : '',
    grant.environment ? `Environment ${grant.environment}` : '',
    grant.folder_id !== 0 ? `Folder ${folderName(grant, folders)}` : '',
  ].filter(Boolean)
  return parts.length > 0 ? parts.join(', ') : ANY_ENVIRONMENT
}

/** The scope only when it narrows the grant to a label, environment or folder; empty for "any environment" and for global actions. */
export function specificScope(grant: Grant, folders: Folder[]): string {
  const scope = grantScope(grant, folders)
  return scope === ANY_ENVIRONMENT ? '' : scope
}

const SUMMARY_GRANTS = 3

/** "Full access", "Read only", "View only" or "Limited: Run jobs (dev), View logs", for a list row. */
export function summarizeToken(token: Pick<ApiToken, 'access' | 'read_only' | 'grants'>, folders: Folder[]): string {
  if (token.access === 'full') {
    return token.read_only ? 'Read only' : 'Full access'
  }
  if (token.grants.length === 0) {
    return 'View only'
  }
  const words = token.grants.map((grant) => {
    const scope = scopeParts(grant, folders).join(', ')
    return scope === '' ? ACTION_WORDS[grant.action] : `${ACTION_WORDS[grant.action]} (${scope})`
  })
  const shown = words.slice(0, SUMMARY_GRANTS).join(', ')
  const more = words.length > SUMMARY_GRANTS ? `, and ${words.length - SUMMARY_GRANTS} more` : ''
  return `${token.read_only ? 'Limited, read only' : 'Limited'}: ${shown}${more}`
}
