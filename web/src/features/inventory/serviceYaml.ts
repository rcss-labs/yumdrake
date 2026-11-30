import type { ServiceSummary } from '../../api/types'

function indentOf(line: string) {
  return line.length - line.trimStart().length
}

function escapeRegExp(text: string) {
  return text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

/**
 * The lines of one environment's block in a service file, from its key (`  dev:`) to the line
 * before the next key at the same or a shallower level. `ServiceEnvironment.line` is where the
 * block's mapping starts, which for block-style YAML is its first field, so the key is found by
 * walking back. Returns the whole source when the block cannot be located.
 */
export function environmentBlock(source: string, service: ServiceSummary, env: string): string {
  const line = service.blocks[env]?.line ?? 0
  const lines = source.split('\n')
  const at = line - 1
  if (line < 1 || at >= lines.length) return source

  const key = escapeRegExp(env)
  const keyOnly = new RegExp(`^\\s*["']?${key}["']?\\s*:\\s*(#.*)?$`)
  const keyStart = new RegExp(`^\\s*["']?${key}["']?\\s*:(\\s|$)`)

  let start = -1
  if (keyStart.test(lines[at] ?? '')) {
    start = at
  } else {
    const fieldIndent = indentOf(lines[at] ?? '')
    for (let i = at - 1; i >= 0; i--) {
      const text = lines[i] ?? ''
      if (text.trim() === '' || indentOf(text) >= fieldIndent) continue
      if (keyOnly.test(text)) start = i
      break
    }
  }
  if (start < 0) return source

  const keyIndent = indentOf(lines[start] ?? '')
  let end = lines.length
  for (let i = start + 1; i < lines.length; i++) {
    const text = lines[i] ?? ''
    if (text.trim() !== '' && indentOf(text) <= keyIndent) {
      end = i
      break
    }
  }
  while (end > start + 1 && (lines[end - 1] ?? '').trim() === '') end--
  return lines.slice(start, end).join('\n')
}
