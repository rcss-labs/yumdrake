export const MIN_PASSWORD_LENGTH = 12

export interface NewPasswordErrors {
  newPassword?: string
  repeat?: string
}

/** The checks made before a new password is sent. The server enforces the same rules again. */
export function checkNewPassword(newPassword: string, repeat: string): NewPasswordErrors {
  const errors: NewPasswordErrors = {}
  if (newPassword.length < MIN_PASSWORD_LENGTH) {
    errors.newPassword = `Use at least ${MIN_PASSWORD_LENGTH} characters`
  }
  if (newPassword !== repeat) {
    errors.repeat = 'The new passwords do not match'
  }
  return errors
}
