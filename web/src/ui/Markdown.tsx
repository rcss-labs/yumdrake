import type { ReactNode } from 'react'
import { Link } from 'react-router-dom'
import { CodeBlock } from './CodeBlock'
import './Markdown.css'

// A renderer for the small Markdown subset the in-app guides use. It builds React elements, never HTML strings.
// Anything it does not recognise stays on the page as plain text.

export interface MarkdownHeading {
  level: number
  text: string
  id: string
}

type Block =
  | { kind: 'heading'; level: number; source: string; text: string; id: string }
  | { kind: 'paragraph'; text: string }
  | { kind: 'list'; ordered: boolean; items: string[] }
  | { kind: 'table'; header: string[]; rows: string[][] }
  | { kind: 'code'; language: string; text: string }
  | { kind: 'quote'; blocks: Block[] }

const fencePattern = /^```\s*(\S*)\s*$/
const headingPattern = /^(#{1,4})\s+(.+?)\s*#*\s*$/
const bulletPattern = /^[-*]\s+(.*)$/
const numberedPattern = /^\d+\.\s+(.*)$/
const tableSeparatorPattern = /^\|?\s*:?-{3,}:?\s*(\|\s*:?-{3,}:?\s*)*\|?$/

/** The text of a piece of inline Markdown without its markers, for ids and tables of contents. */
function plainText(source: string): string {
  return source
    .replace(/`([^`]*)`/g, '$1')
    .replace(/\*\*(.+?)\*\*/g, '$1')
    .replace(/\[([^\]]*)\]\([^)]*\)/g, '$1')
}

function slugify(text: string): string {
  return text
    .toLowerCase()
    .replace(/[^\p{L}\p{N}\s_-]/gu, '')
    .trim()
    .replace(/\s+/g, '-')
}

/** Splits a table row at pipes that are not inside backticks. */
function splitRow(line: string): string[] {
  const cells: string[] = []
  let current = ''
  let inCode = false
  for (const char of line.trim()) {
    if (char === '`') inCode = !inCode
    if (char === '|' && !inCode) {
      cells.push(current)
      current = ''
    } else {
      current += char
    }
  }
  cells.push(current)
  if (cells[0]?.trim() === '') cells.shift()
  if (cells.length > 0 && cells[cells.length - 1]?.trim() === '') cells.pop()
  return cells.map((cell) => cell.trim())
}

function startsBlock(line: string, next: string | undefined): boolean {
  return (
    fencePattern.test(line) ||
    headingPattern.test(line) ||
    bulletPattern.test(line) ||
    numberedPattern.test(line) ||
    line.startsWith('>') ||
    (line.startsWith('|') && next !== undefined && tableSeparatorPattern.test(next.trim()))
  )
}

function parseBlocks(lines: string[], slugs: Map<string, number>): Block[] {
  const blocks: Block[] = []
  let index = 0
  while (index < lines.length) {
    const line = lines[index] ?? ''
    const next = lines[index + 1]
    if (line.trim() === '') {
      index++
      continue
    }

    const fence = fencePattern.exec(line)
    if (fence) {
      const body: string[] = []
      index++
      while (index < lines.length && !/^```\s*$/.test(lines[index] ?? '')) {
        body.push(lines[index] ?? '')
        index++
      }
      index++ // the closing fence
      blocks.push({ kind: 'code', language: fence[1] ?? '', text: body.join('\n') })
      continue
    }

    const heading = headingPattern.exec(line)
    if (heading) {
      const source = heading[2] ?? ''
      const base = slugify(plainText(source))
      const seen = slugs.get(base) ?? 0
      slugs.set(base, seen + 1)
      blocks.push({
        kind: 'heading',
        level: (heading[1] ?? '#').length,
        source,
        text: plainText(source),
        id: seen === 0 ? base : `${base}-${seen}`,
      })
      index++
      continue
    }

    if (line.startsWith('|') && next !== undefined && tableSeparatorPattern.test(next.trim())) {
      const rows: string[][] = []
      index += 2
      while (index < lines.length && (lines[index] ?? '').startsWith('|')) {
        rows.push(splitRow(lines[index] ?? ''))
        index++
      }
      blocks.push({ kind: 'table', header: splitRow(line), rows })
      continue
    }

    if (line.startsWith('>')) {
      const quoted: string[] = []
      while (index < lines.length && (lines[index] ?? '').startsWith('>')) {
        quoted.push((lines[index] ?? '').replace(/^>\s?/, ''))
        index++
      }
      blocks.push({ kind: 'quote', blocks: parseBlocks(quoted, slugs) })
      continue
    }

    const ordered = numberedPattern.test(line)
    if (ordered || bulletPattern.test(line)) {
      const pattern = ordered ? numberedPattern : bulletPattern
      const items: string[] = []
      while (index < lines.length) {
        const item = pattern.exec(lines[index] ?? '')
        if (item) {
          items.push(item[1] ?? '')
        } else if (/^\s+\S/.test(lines[index] ?? '') && items.length > 0) {
          items[items.length - 1] += ` ${(lines[index] ?? '').trim()}`
        } else {
          break
        }
        index++
      }
      blocks.push({ kind: 'list', ordered, items })
      continue
    }

    const paragraph: string[] = []
    while (index < lines.length && (lines[index] ?? '').trim() !== '' && (paragraph.length === 0 || !startsBlock(lines[index] ?? '', lines[index + 1]))) {
      paragraph.push((lines[index] ?? '').trim())
      index++
    }
    blocks.push({ kind: 'paragraph', text: paragraph.join(' ') })
  }
  return blocks
}

function parse(source: string): Block[] {
  return parseBlocks(source.replace(/\r\n?/g, '\n').split('\n'), new Map())
}

function collectHeadings(blocks: Block[]): MarkdownHeading[] {
  return blocks.flatMap((block) => {
    if (block.kind === 'heading') return [{ level: block.level, text: block.text, id: block.id }]
    if (block.kind === 'quote') return collectHeadings(block.blocks)
    return []
  })
}

/** The headings of a document, in order, with the ids Markdown gives them. */
export function markdownHeadings(source: string): MarkdownHeading[] {
  return collectHeadings(parse(source))
}

/**
 * The text under the heading called `heading` (its plain text), up to the next heading of the same or a higher
 * level; the heading line itself is left out. `nth` picks one of several equal headings. Undefined when there is none.
 */
export function markdownSection(source: string, heading: string, nth = 0): string | undefined {
  const lines = source.replace(/\r\n?/g, '\n').split('\n')
  let inFence = false
  let seen = 0
  let startLevel = 0
  let start = -1
  for (let index = 0; index < lines.length; index++) {
    const line = lines[index] ?? ''
    if (fencePattern.test(line) || (inFence && /^```\s*$/.test(line))) {
      inFence = !inFence
      continue
    }
    if (inFence) continue
    const found = headingPattern.exec(line)
    if (!found) continue
    const level = (found[1] ?? '#').length
    if (start < 0) {
      if (plainText(found[2] ?? '') === heading && seen++ === nth) {
        start = index + 1
        startLevel = level
      }
    } else if (level <= startLevel) {
      return lines.slice(start, index).join('\n')
    }
  }
  return start < 0 ? undefined : lines.slice(start).join('\n')
}

const linkPattern = /^\[([^\]]+)\]\(([^)\s]+)\)/

/** Where a link goes inside the application; undefined leaves the link as plain text. */
export type LinkResolver = (href: string) => string | undefined

function renderLink(label: string, href: string, key: number, resolveLink?: LinkResolver): ReactNode {
  const text = renderInline(label, resolveLink)
  if (/^https?:\/\//.test(href)) {
    return (
      <a key={key} href={href} target="_blank" rel="noopener noreferrer">
        {text}
      </a>
    )
  }
  if (resolveLink) {
    const address = resolveLink(href)
    if (address === undefined) return <span key={key}>{text}</span>
    if (address.startsWith('#')) {
      return (
        <a key={key} href={address}>
          {text}
        </a>
      )
    }
    return (
      <Link key={key} to={address}>
        {text}
      </Link>
    )
  }
  if (href.startsWith('#')) {
    return (
      <a key={key} href={href}>
        {text}
      </a>
    )
  }
  // Relative links point at files that are not part of the application.
  return <span key={key}>{text}</span>
}

function renderInline(source: string, resolveLink?: LinkResolver): ReactNode[] {
  const nodes: ReactNode[] = []
  let text = ''
  let index = 0
  const flush = () => {
    if (text !== '') nodes.push(text)
    text = ''
  }
  while (index < source.length) {
    const rest = source.slice(index)
    if (rest.startsWith('`')) {
      const end = source.indexOf('`', index + 1)
      if (end > index + 1) {
        flush()
        nodes.push(<code key={nodes.length}>{source.slice(index + 1, end)}</code>)
        index = end + 1
        continue
      }
    } else if (rest.startsWith('**')) {
      const end = source.indexOf('**', index + 2)
      if (end > index + 2) {
        flush()
        nodes.push(<strong key={nodes.length}>{renderInline(source.slice(index + 2, end), resolveLink)}</strong>)
        index = end + 2
        continue
      }
    } else if (rest.startsWith('[')) {
      const link = linkPattern.exec(rest)
      if (link) {
        flush()
        nodes.push(renderLink(link[1] ?? '', link[2] ?? '', nodes.length, resolveLink))
        index += link[0].length
        continue
      }
    }
    text += source[index]
    index++
  }
  flush()
  return nodes
}

function renderBlock(block: Block, key: number, baseLevel: number, resolveLink?: LinkResolver): ReactNode {
  switch (block.kind) {
    case 'heading': {
      const Tag = `h${Math.max(1, Math.min(block.level - 1 + baseLevel, 6))}` as 'h1'
      return (
        <Tag key={key} id={block.id}>
          {renderInline(block.source, resolveLink)}
        </Tag>
      )
    }
    case 'paragraph':
      return <p key={key}>{renderInline(block.text, resolveLink)}</p>
    case 'list': {
      const Tag = block.ordered ? 'ol' : 'ul'
      return (
        <Tag key={key}>
          {block.items.map((item, itemIndex) => (
            <li key={itemIndex}>{renderInline(item, resolveLink)}</li>
          ))}
        </Tag>
      )
    }
    case 'table':
      return (
        <div key={key} className="md-table">
          <table>
            <thead>
              <tr>
                {block.header.map((cell, cellIndex) => (
                  <th key={cellIndex}>{renderInline(cell, resolveLink)}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {block.rows.map((row, rowIndex) => (
                <tr key={rowIndex}>
                  {row.map((cell, cellIndex) => (
                    <td key={cellIndex}>{renderInline(cell, resolveLink)}</td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )
    case 'code':
      return (
        <CodeBlock key={key} label={block.language ? `${block.language} example` : 'example'}>
          {block.text}
        </CodeBlock>
      )
    case 'quote':
      return (
        <aside key={key} className="md-callout">
          {block.blocks.map((inner, innerIndex) => renderBlock(inner, innerIndex, baseLevel, resolveLink))}
        </aside>
      )
  }
}

export interface MarkdownProps {
  source: string
  // The tag level of a "#" heading: 1 gives h1, 2 gives h2. Lets a page keep its own single h1.
  baseLevel?: number
  // Decides where a link that is not a web address goes (it also sees "#heading" links). Without it, "#" links
  // stay in-page anchors and other relative links stay plain text.
  resolveLink?: LinkResolver
}

export function Markdown({ source, baseLevel = 1, resolveLink }: MarkdownProps) {
  return <div className="md">{parse(source).map((block, index) => renderBlock(block, index, baseLevel, resolveLink))}</div>
}
