import { useId, type ReactNode } from 'react'
import type { Folder, Grant, TokenPermissions as Permissions } from '../../api/types'
import { ACTION_WORDS } from '../admin/grantWords'
import { Note } from '../../ui'
import { ANY_ENVIRONMENT, grantKey, grantScope, optionsWithHeld, specificScope } from './permissionChoices'
import {
  availablePresets,
  describeToken,
  groupHint,
  groupRows,
  isOffUnderReadOnly,
  presetGrants,
  type PermissionGroup,
} from './permissionGroups'
import './tokens.css'

interface TokenPermissionsProps {
  value: Permissions
  onChange: (value: Permissions) => void
  /** What may be ticked. Grants already in `value` that are missing here are still listed, ticked. */
  options: Grant[]
  folders: Folder[]
  /** Fields that come before the choices in the form column, such as the token's name. */
  leading?: ReactNode
  /** What goes under the summary: the button that saves or creates, and anything that goes with it. */
  actions: ReactNode
}

interface PermissionGroupBoxProps {
  group: PermissionGroup
  rows: Grant[]
  allRows: Grant[]
  value: Permissions
  folders: Folder[]
  onChange: (grants: Grant[]) => void
}

function PermissionGroupBox({ group, rows, allRows, value, folders, onChange }: PermissionGroupBoxProps) {
  const titleId = useId()
  const off = value.read_only && isOffUnderReadOnly(group.id)
  const ticked = new Set(value.grants.map(grantKey))
  const inGroup = new Set(rows.map(grantKey))
  const outside = value.grants.filter((grant) => !inGroup.has(grantKey(grant)))

  const toggle = (grant: Grant, on: boolean) => {
    const rest = value.grants.filter((held) => grantKey(held) !== grantKey(grant))
    onChange(on ? [...rest, grant] : rest)
  }
  const countOf = (action: string) => allRows.filter((row) => row.action === action).length

  return (
    <div className={off ? 'token-perms-box token-perms-off' : 'token-perms-box'} role="group" aria-labelledby={titleId}>
      <div className="token-perms-box-head">
        <b id={titleId}>{group.title}</b>
        <span>
          <button
            type="button"
            className="token-perms-link"
            disabled={off}
            aria-label={`All ${group.title} permissions`}
            onClick={() => onChange([...outside, ...rows])}
          >
            All
          </button>
          {' · '}
          <button
            type="button"
            className="token-perms-link"
            disabled={off}
            aria-label={`None of the ${group.title} permissions`}
            onClick={() => onChange(outside)}
          >
            None
          </button>
        </span>
      </div>
      <p className="token-perms-box-hint">{groupHint(group, value.read_only)}</p>
      {rows.map((grant) => {
        const scope = specificScope(grant, folders)
        // Two options for one action must stay tellable apart by name, even when one of them is "any environment".
        const spokenScope = scope !== '' ? scope : countOf(grant.action) > 1 ? grantScope(grant, folders) || ANY_ENVIRONMENT : ''
        const name = ACTION_WORDS[grant.action]
        return (
          <label className="token-perm" key={grantKey(grant)}>
            <input
              type="checkbox"
              aria-label={spokenScope === '' ? name : `${name} — ${spokenScope}`}
              checked={ticked.has(grantKey(grant))}
              disabled={off}
              onChange={(event) => toggle(grant, event.target.checked)}
            />
            <span>
              <span>{name}</span>
              {scope !== '' && <span className="token-perm-scope">{scope}</span>}
            </span>
          </label>
        )
      })}
    </div>
  )
}

/**
 * The choice of what a token may do, as a form column and a summary column: full or limited, read only or not,
 * and which permissions to give, grouped by what they are for.
 */
export function TokenPermissions({ value, onChange, options, folders, leading, actions }: TokenPermissionsProps) {
  const radioName = useId()
  const readOnlyNameId = useId()
  const readOnlyHintId = useId()
  const limited = value.access === 'limited'
  const rows = optionsWithHeld(options, value.grants)
  const groups = groupRows(rows)
  const presets = availablePresets(rows)
  const scoped = rows.map((grant) => grantScope(grant, folders)).filter((scope) => scope !== '')
  const onlyAnyEnvironment = scoped.length > 0 && scoped.every((scope) => scope === ANY_ENVIRONMENT)
  const description = describeToken(value, rows, folders)

  return (
    <div className="token-perms">
      <div className="token-perms-layout">
        <div className="token-perms-fields">
          {leading}
          <fieldset className="token-perms-set">
            <legend>How much can it do?</legend>
            <div className="token-perms-choices">
              <label className="token-perms-choice">
                <input type="radio" name={radioName} checked={limited} onChange={() => onChange({ ...value, access: 'limited' })} />
                <strong>Limited</strong>
                <span>Only the permissions you tick below</span>
              </label>
              <label className="token-perms-choice">
                <input type="radio" name={radioName} checked={!limited} onChange={() => onChange({ ...value, access: 'full' })} />
                <strong>Full access</strong>
                <span>Everything you can do, now and later</span>
              </label>
            </div>
          </fieldset>
          <label className="token-perms-switch">
            <input
              type="checkbox"
              checked={value.read_only}
              aria-labelledby={readOnlyNameId}
              aria-describedby={readOnlyHintId}
              onChange={(event) => onChange({ ...value, read_only: event.target.checked })}
            />
            <div>
              <strong id={readOnlyNameId}>Read only</strong>
              <span id={readOnlyHintId}>It can look, and is refused every change, whatever else is ticked</span>
            </div>
          </label>
          {limited && (
            <fieldset className="token-perms-set">
              <legend>Permissions</legend>
              {rows.length === 0 ? (
                <Note>You have no permissions to give, so a limited token can only view.</Note>
              ) : (
                <>
                  <div className="token-perms-presets">
                    <span className="token-perms-muted">Start from</span>
                    {presets.map((preset) => (
                      <button
                        key={preset.id}
                        type="button"
                        className="token-perms-chip"
                        onClick={() => onChange({ ...value, grants: presetGrants(preset, rows) })}
                      >
                        {preset.label}
                      </button>
                    ))}
                  </div>
                  <div className="token-perms-groups">
                    {groups.map(({ group, rows: groupRowsList }) => (
                      <PermissionGroupBox
                        key={group.id}
                        group={group}
                        rows={groupRowsList}
                        allRows={rows}
                        value={value}
                        folders={folders}
                        onChange={(grants) => onChange({ ...value, grants })}
                      />
                    ))}
                  </div>
                  {onlyAnyEnvironment && (
                    <p className="token-perms-scope-note">
                      Permissions that can be scoped apply to any environment here. One limited to a label, environment or folder is shown
                      with that scope.
                    </p>
                  )}
                </>
              )}
            </fieldset>
          )}
        </div>
        <aside className="token-perms-summary">
          <div aria-live="polite" className="token-perms-summary-text">
            <h3>This token</h3>
            <p className="token-perms-verdict">{description.verdict}</p>
            {description.items.length > 0 && (
              <ul className="token-perms-can">
                {description.items.map((item) => (
                  <li key={item.text} className={item.yes ? undefined : 'token-perms-no'}>
                    {item.text}
                  </li>
                ))}
              </ul>
            )}
            {description.warning !== '' && <p className="token-perms-warning">{description.warning}</p>}
          </div>
          <div className="token-perms-actions">{actions}</div>
        </aside>
      </div>
    </div>
  )
}
