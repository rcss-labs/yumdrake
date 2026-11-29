import { useState, type FormEvent } from 'react'
import { errorMessage } from '../../api/client'
import { checkNewPassword, type NewPasswordErrors } from '../../auth/newPassword'
import { useMe } from '../../auth/session'
import { Button, Card, Field, Note, PageHeader, TextInput } from '../../ui'
import { useChangePassword } from './queries'
import './profile.css'

function ChangePasswordCard() {
  const change = useChangePassword()
  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [repeat, setRepeat] = useState('')
  const [errors, setErrors] = useState<NewPasswordErrors>({})
  const [failure, setFailure] = useState('')
  const [changed, setChanged] = useState(false)

  const submit = (event: FormEvent) => {
    event.preventDefault()
    setFailure('')
    setChanged(false)
    const found = checkNewPassword(next, repeat)
    setErrors(found)
    if (found.newPassword !== undefined || found.repeat !== undefined) {
      return
    }
    change.mutate(
      { current_password: current, new_password: next },
      {
        onSuccess: () => {
          setCurrent('')
          setNext('')
          setRepeat('')
          setChanged(true)
        },
        onError: (error) => setFailure(errorMessage(error)),
        // The passwords are in the mutation's variables; drop them once it has settled.
        onSettled: () => change.reset(),
      },
    )
  }

  return (
    <Card>
      <h2>Change password</h2>
      <form className="profile-form" onSubmit={submit} noValidate>
        <Field label="Current password">
          <TextInput type="password" autoComplete="current-password" value={current} onChange={(event) => setCurrent(event.target.value)} />
        </Field>
        <Field label="New password" error={errors.newPassword}>
          <TextInput type="password" autoComplete="new-password" value={next} onChange={(event) => setNext(event.target.value)} />
        </Field>
        <Field label="Repeat new password" error={errors.repeat}>
          <TextInput type="password" autoComplete="new-password" value={repeat} onChange={(event) => setRepeat(event.target.value)} />
        </Field>
        {failure !== '' && <Note tone="error">{failure}</Note>}
        {changed && <Note tone="success">Your password was changed. Your other sessions were signed out.</Note>}
        <div>
          <Button type="submit" variant="primary" loading={change.isPending}>
            Change password
          </Button>
        </div>
      </form>
    </Card>
  )
}

export function ProfilePage() {
  const me = useMe()
  return (
    <>
      <PageHeader title="Profile" />
      <Card>
        <p className="profile-name">{me.name}</p>
        <p className="profile-email">{me.email}</p>
      </Card>
      {me.source === 'local' && <ChangePasswordCard />}
      {me.source === 'saml' && <Note>Your password is managed by your identity provider.</Note>}
      {me.source === 'service' && <Note>Service accounts sign in with tokens.</Note>}
    </>
  )
}
