import { useState, type FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import type { TokenPermissions as Permissions } from '../../api/types'
import { useMe } from '../../auth/session'
import { Button, Card, Facts, Field, Note, PageHeader, TextInput } from '../../ui'
import { useFolderChoices } from '../admin/groupsQueries'
import { TokenPermissions } from './TokenPermissions'
import { defaultPermissions, grantOptions } from './permissionChoices'
import { permissionsToSend } from './permissionGroups'
import { useConfirmDevice, useLookUpDeviceRequest } from './queries'
import './tokens.css'

// Seconds as a short phrase: "42 seconds ago", "3 minutes ago".
function ago(seconds: number): string {
  if (seconds < 60) {
    return `${seconds} second${seconds === 1 ? '' : 's'} ago`
  }
  const minutes = Math.floor(seconds / 60)
  return `${minutes} minute${minutes === 1 ? '' : 's'} ago`
}

// The page never reads a code from its address: a link someone else sends must not pre-fill it.
// The person types the code their own terminal shows, sees who started the sign-in, and only then
// can confirm.
export function ConfirmDevicePage() {
  const me = useMe()
  const folders = useFolderChoices().data?.folders ?? []
  const [typed, setTyped] = useState('')
  const [permissions, setPermissions] = useState<Permissions>(defaultPermissions)
  const lookup = useLookUpDeviceRequest()
  const confirm = useConfirmDevice()
  const code = typed.trim().toUpperCase()
  const details = lookup.data

  function onSubmit(event: FormEvent) {
    event.preventDefault()
    if (code !== '') {
      lookup.mutate(code)
    }
  }

  return (
    <>
      <PageHeader title="Confirm a CLI sign-in" />
      <Card className="confirm-box">
        {confirm.isSuccess ? (
          <p>
            Code <span className="mono">{confirm.variables?.user_code}</span> is confirmed. You can return to the terminal; it signs in on its own.
          </p>
        ) : (
          <>
            <p>
              Run <span className="mono">yumdrake login</span> in your terminal, then type the code it shows here.
            </p>
            <form className="confirm-box" onSubmit={onSubmit}>
              <Field label="Sign-in code">
                <TextInput
                  value={typed}
                  autoComplete="off"
                  spellCheck={false}
                  onChange={(event) => {
                    setTyped(event.target.value)
                    lookup.reset()
                    confirm.reset()
                  }}
                />
              </Field>
              <Button type="submit" loading={lookup.isPending} disabled={code === ''}>
                Show who is asking
              </Button>
            </form>
            {lookup.isError && <Note tone="error">{errorMessage(lookup.error)}</Note>}
            {details && (
              <>
                <Facts
                  items={[
                    { label: 'Asked from', value: details.requested_from || 'unknown' },
                    { label: 'Client', value: details.user_agent || 'unknown' },
                    { label: 'Started', value: ago(details.started_seconds_ago) },
                  ]}
                />
                <Note tone="warning">
                  Only confirm a code your own terminal is showing right now. Someone who sends you a code is trying to sign in as you.
                </Note>
                <TokenPermissions
                  value={permissions}
                  onChange={setPermissions}
                  options={grantOptions(me, false)}
                  folders={folders}
                  actions={
                    <>
                      {confirm.isError && <Note tone="error">{errorMessage(confirm.error)}</Note>}
                      <Button
                        variant="primary"
                        loading={confirm.isPending}
                        onClick={() => confirm.mutate({ user_code: code, ...permissionsToSend(permissions) })}
                      >
                        Confirm this sign-in for the command line
                      </Button>
                    </>
                  }
                />
              </>
            )}
          </>
        )}
      </Card>
    </>
  )
}
