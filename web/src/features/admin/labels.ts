/** The one rule for a label, the same as the Go validator `spec.ValidLabel`. */
export const LABEL_PATTERN = /^[a-z][a-z0-9-]{0,31}$/

export const LABEL_MESSAGE = 'A label is lowercase letters, digits and hyphens, starting with a letter, at most 32 characters'

/** What is wrong with a label the person typed; an empty value is not an error here. */
export function labelError(value: string): string | undefined {
  return value === '' || LABEL_PATTERN.test(value) ? undefined : LABEL_MESSAGE
}
