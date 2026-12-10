import { useId } from 'react'
import type { Folder, Grant, TokenPermissions as Permissions } from '../../api/types'
import { ACTION_WORDS } from '../admin/grantWords'
import { Checkbox, Note } from '../../ui'
import { grantKey, grantScope, optionsWithHeld } from './permissionChoices'
import './tokens.css'

interface TokenPermissionsProps {
  value: Permissions
  onChange: (value: Permissions) => void
  /** What may be ticked. Grants already in `value` that are missing here are still listed, ticked. */
  options: Grant[]
  folders: Folder[]
}

/** The choice of what a token may do: full or limited, read only or not, and which permissions to give. */
export function TokenPermissions({ value, onChange, options, folders }: TokenPermissionsProps) {
  const name = useId()
  const hintId = useId()
  const limited = value.access === 'limited'
  const rows = optionsWithHeld(options, value.grants)
  const ticked = new Set(value.grants.map(grantKey))

  const toggle = (grant: Grant, on: boolean) => {
    const rest = value.grants.filter((held) => grantKey(held) !== grantKey(grant))
    onChange({ ...value, grants: on ? [...rest, grant] : rest })
  }

  return (
    <div className="token-perms">
      <fieldset className="token-perms-group">
        <legend>Access</legend>
        <label className="ui-check">
          <input type="radio" name={name} checked={limited} onChange={() => onChange({ ...value, access: 'limited' })} />
          <span>Limited — only what you tick below</span>
        </label>
        <label className="ui-check">
          <input type="radio" name={name} checked={!limited} onChange={() => onChange({ ...value, access: 'full', grants: [] })} />
          <span>Full access — everything you can do</span>
        </label>
      </fieldset>
      <div>
        <Checkbox
          label="Read only"
          checked={value.read_only}
          aria-describedby={hintId}
          onChange={(event) => onChange({ ...value, read_only: event.target.checked })}
        />
        <p className="ui-field-hint token-perms-hint" id={hintId}>
          Can look, never change anything
        </p>
      </div>
      {limited && (
        <fieldset className="token-perms-group">
          <legend>Allowed actions</legend>
          {rows.length === 0 ? (
            <Note>You have no permissions to give, so a limited token can only view.</Note>
          ) : (
            rows.map((grant) => {
              const scope = grantScope(grant, folders)
              return (
                <Checkbox
                  key={grantKey(grant)}
                  label={scope === '' ? ACTION_WORDS[grant.action] : `${ACTION_WORDS[grant.action]} — ${scope}`}
                  checked={ticked.has(grantKey(grant))}
                  onChange={(event) => toggle(grant, event.target.checked)}
                />
              )
            })
          )}
          {rows.length > 0 && value.grants.length === 0 && <Note>Nothing is ticked, so this token can only view.</Note>}
        </fieldset>
      )}
    </div>
  )
}
