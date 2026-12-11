export type AnswerInline =
  | { kind: 'text'; text: string }
  | { kind: 'strong'; text: string }
  | { kind: 'code'; text: string }
  | { kind: 'link'; label: string; target: string }
  | { kind: 'cite'; n: number }

export type AnswerNode =
  | { kind: 'paragraph'; parts: AnswerInline[] }
  | { kind: 'list'; ordered: boolean; items: AnswerInline[][] }
  | { kind: 'code'; text: string }

const FENCE = /^\s*```/
const BULLET = /^\s*[-*]\s+(.*)$/
const NUMBERED = /^\s*\d+\.\s+(.*)$/

// Inline syntax is tried at each position; anything that does not match in full stays text.
const IMAGE = /^!\[[^\]\n]*\]\([^)\s]*\)/
const LINK = /^\[([^\]\n]+)\]\(([^)\s]*)\)/
const CITE = /^\[(\d{1,4})\]/
const CODE = /^`([^`\n]+)`/
const STRONG = /^\*\*([^*\n]+)\*\*/

export function parseInline(source: string): AnswerInline[] {
  const parts: AnswerInline[] = []
  let pending = ''
  const flush = () => {
    if (pending) parts.push({ kind: 'text', text: pending })
    pending = ''
  }
  let index = 0
  while (index < source.length) {
    const rest = source.slice(index)
    const char = rest.charAt(0)
    let match: RegExpMatchArray | null = null
    if (char === '!' && (match = rest.match(IMAGE))) {
      pending += match[0]
    } else if (char === '`' && (match = rest.match(CODE))) {
      flush()
      parts.push({ kind: 'code', text: match[1] ?? '' })
    } else if (char === '*' && (match = rest.match(STRONG))) {
      flush()
      parts.push({ kind: 'strong', text: match[1] ?? '' })
    } else if (char === '[' && (match = rest.match(LINK))) {
      flush()
      parts.push({ kind: 'link', label: match[1] ?? '', target: match[2] ?? '' })
    } else if (char === '[' && (match = rest.match(CITE))) {
      flush()
      parts.push({ kind: 'cite', n: Number(match[1] ?? 0) })
    } else {
      pending += char
      index += 1
      continue
    }
    index += match[0].length
  }
  flush()
  return parts
}

export function parseAnswer(text: string): AnswerNode[] {
  const nodes: AnswerNode[] = []
  const lines = text.replace(/\r\n?/g, '\n').split('\n')
  let paragraph: string[] = []
  let list: { ordered: boolean; items: AnswerInline[][] } | null = null

  const endParagraph = () => {
    if (paragraph.length) nodes.push({ kind: 'paragraph', parts: parseInline(paragraph.join('\n')) })
    paragraph = []
  }
  const endList = () => {
    if (list) nodes.push({ kind: 'list', ...list })
    list = null
  }

  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i] ?? ''
    if (FENCE.test(line)) {
      endParagraph()
      endList()
      const body: string[] = []
      i += 1
      while (i < lines.length && !FENCE.test(lines[i] ?? '')) {
        body.push(lines[i] ?? '')
        i += 1
      }
      nodes.push({ kind: 'code', text: body.join('\n') })
      continue
    }
    if (line.trim() === '') {
      endParagraph()
      endList()
      continue
    }
    const bullet = line.match(BULLET)
    const numbered = bullet ? null : line.match(NUMBERED)
    const item = bullet ?? numbered
    if (item) {
      endParagraph()
      const ordered = numbered !== null
      if (list && list.ordered !== ordered) endList()
      if (!list) list = { ordered, items: [] }
      list.items.push(parseInline(item[1] ?? ''))
      continue
    }
    endList()
    paragraph.push(line)
  }
  endParagraph()
  endList()
  return nodes
}

/** A target the answer may link to inside the app: one leading slash, no scheme, no backslash. */
export function isAppPath(target: string): boolean {
  return /^\/(?![/\\])[^\\\s]*$/.test(target)
}
