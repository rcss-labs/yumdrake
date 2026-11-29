import { useMutation } from '@tanstack/react-query'
import { useEffect, useState, type FormEvent } from 'react'
import { Link } from 'react-router-dom'
import { api, errorMessage } from '../api/client'
import type { ApiError } from '../api/error'
import type { RedeemPasswordResetRequest } from '../api/types'
import { checkNewPassword, type NewPasswordErrors } from './newPassword'
import './sign-in.css'

const RESET_PATH = '/reset-password'

function useRedeemPasswordReset() {
  return useMutation<void, ApiError, RedeemPasswordResetRequest>({
    mutationFn: (body) => api<void>('POST', '/api/v1/auth/password-reset', body),
    gcTime: 0,
  })
}

/**
 * The public page a reset link opens. The token is the part of the link after "#", so it never reaches the server
 * in the address; it is read once and taken out of the address bar.
 */
export function ResetPasswordPage() {
  const [token] = useState(() => window.location.hash.slice(1))
  useEffect(() => {
    window.history.replaceState(null, '', RESET_PATH)
  }, [])

  const redeem = useRedeemPasswordReset()
  const [next, setNext] = useState('')
  const [repeat, setRepeat] = useState('')
  const [errors, setErrors] = useState<NewPasswordErrors>({})
  const [failure, setFailure] = useState('')
  const [done, setDone] = useState(false)

  const submit = (event: FormEvent) => {
    event.preventDefault()
    setFailure('')
    const found = checkNewPassword(next, repeat)
    setErrors(found)
    if (found.newPassword !== undefined || found.repeat !== undefined) {
      return
    }
    redeem.mutate(
      { token, new_password: next },
      {
        onSuccess: () => {
          setNext('')
          setRepeat('')
          setDone(true)
        },
        onError: (error) => setFailure(errorMessage(error)),
        // The new password is in the mutation's variables; drop it once the request has settled.
        onSettled: () => redeem.reset(),
      },
    )
  }

  return (
    <main className="sign-in">
      <div className="sign-in-card">
        <h1 className="sign-in-brand">
          <span className="sign-in-logo" aria-hidden="true">
            <span style={{ height: 10 }} />
            <span style={{ height: 16 }} />
            <span style={{ height: 6 }} />
          </span>
          Yumdrake
        </h1>
        {done ? (
          <div className="sign-in-form">
            <p>Your password was set. You can now sign in.</p>
            <Link className="sign-in-button sign-in-primary" to="/sign-in">
              Sign in
            </Link>
          </div>
        ) : token === '' ? (
          <p className="sign-in-error" role="alert">
            This reset link is incomplete. Ask an administrator for a new one.
          </p>
        ) : (
          <form className="sign-in-form" onSubmit={submit} noValidate>
            <h2>Set a new password</h2>
            <label className="sign-in-field">
              New password
              <input type="password" name="new_password" autoComplete="new-password" value={next} onChange={(event) => setNext(event.target.value)} />
            </label>
            {errors.newPassword && <p className="sign-in-error">{errors.newPassword}</p>}
            <label className="sign-in-field">
              Repeat new password
              <input type="password" name="repeat_new_password" autoComplete="new-password" value={repeat} onChange={(event) => setRepeat(event.target.value)} />
            </label>
            {errors.repeat && <p className="sign-in-error">{errors.repeat}</p>}
            {failure !== '' && (
              <p className="sign-in-error" role="alert">
                {failure}
              </p>
            )}
            <button type="submit" className="sign-in-button sign-in-primary" disabled={redeem.isPending}>
              {redeem.isPending ? 'Setting password' : 'Set password'}
            </button>
          </form>
        )}
      </div>
    </main>
  )
}
