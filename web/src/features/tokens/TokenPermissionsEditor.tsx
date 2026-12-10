import { useState, type FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import type { ApiError } from '../../api/error'
import type { ApiToken, Folder, Grant, TokenPermissions as Permissions } from '../../api/types'
import { Button, Note } from '../../ui'
import { TokenPermissions } from './TokenPermissions'
import { permissionsToSend } from './permissionGroups'
import './tokens.css'

interface TokenPermissionsEditorProps {
  token: ApiToken
  options: Grant[]
  folders: Folder[]
  saving: boolean
  error: ApiError | null
  onSave: (permissions: Permissions) => void
  onCancel: () => void
}

/** The picker filled in with what a token holds now, with Save and Cancel. */
export function TokenPermissionsEditor({ token, options, folders, saving, error, onSave, onCancel }: TokenPermissionsEditorProps) {
  const [value, setValue] = useState<Permissions>({ access: token.access, read_only: token.read_only, grants: token.grants })

  const submit = (event: FormEvent) => {
    event.preventDefault()
    onSave(permissionsToSend(value))
  }

  return (
    <form className="token-perms-edit" aria-label={`Edit permissions of ${token.name}`} onSubmit={submit}>
      <h3>Permissions of {token.name}</h3>
      <TokenPermissions
        value={value}
        onChange={setValue}
        options={options}
        folders={folders}
        actions={
          <>
            {error && <Note tone="error">{errorMessage(error)}</Note>}
            <div className="token-perms-buttons">
              <Button type="button" onClick={onCancel}>
                Cancel
              </Button>
              <Button type="submit" variant="primary" loading={saving}>
                Save permissions
              </Button>
            </div>
          </>
        }
      />
    </form>
  )
}
