// Decides whether the code block of a guide really uses a step or a block. A key named like a block can also be
// a field of something else (the `inputs:` of a run-job step, `health: true` on a verify step, the `when:` of
// an approval block), so each kind is matched where it can only be that block.

/** True when a fenced code block of a guide uses the entry. */
export type UsedIn = (code: string) => boolean

/** A step: "use: <id>" on its own line, with optional quotes or a trailing comment. */
export const stepUse =
  (id: string): UsedIn =>
  (code) =>
    new RegExp(`^\\s*(?:-\\s+)?use:\\s*['"]?${id}['"]?\\s*(?:#.*)?$`, 'm').test(code)

/** A job block: its key at column 0 of the job file. */
export const jobBlock =
  (key: string): UsedIn =>
  (code) =>
    new RegExp(`^${key}:`, 'm').test(code)

/** A service block: under an environment (four spaces) of a code block that starts a service file's `environments:`. */
export const serviceBlock =
  (key: string): UsedIn =>
  (code) =>
    /^environments:/m.test(code) && new RegExp(`^ {4}${key}:\\s*(?:#.*)?$`, 'm').test(code)

interface StepField {
  key: string
  inline: boolean
}

/** The fields written directly on a step: the keys at the indent of the step's first key, after its "- ". */
function stepFields(code: string): StepField[] {
  const fields: StepField[] = []
  let fieldIndent: number | undefined
  for (const line of code.split('\n')) {
    if (line.trim() === '' || line.trim().startsWith('#')) continue
    const indent = line.length - line.trimStart().length
    const item = /^(\s*)-\s+([A-Za-z_][\w-]*):\s*(.*)$/.exec(line)
    if (item) {
      fieldIndent = (item[1] ?? '').length + 2
      fields.push({ key: item[2] ?? '', inline: !isEmptyValue(item[3] ?? '') })
      continue
    }
    if (fieldIndent === undefined) continue
    if (indent < fieldIndent) {
      fieldIndent = undefined
      continue
    }
    const field = indent === fieldIndent ? /^\s*([A-Za-z_][\w-]*):\s*(.*)$/.exec(line) : null
    if (field) fields.push({ key: field[1] ?? '', inline: !isEmptyValue(field[2] ?? '') })
  }
  return fields
}

function isEmptyValue(value: string): boolean {
  return value === '' || value.startsWith('#')
}

/**
 * A step block: a field of a step with the right shape. "inline" has its value on the line (`when: '...'`),
 * "mapping" has a nested value, "any" has either.
 */
export const stepBlock =
  (key: string, shape: 'inline' | 'mapping' | 'any'): UsedIn =>
  (code) =>
    stepFields(code).some((field) => field.key === key && (shape === 'any' || (shape === 'inline') === field.inline))
