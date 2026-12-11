import { describe, expect, it } from 'vitest'
import { parseAnswer, type AnswerInline } from './answerModel'

function inlineParts(text: string): AnswerInline[] {
  const node = parseAnswer(text)[0]
  return node?.kind === 'paragraph' ? node.parts : []
}

describe('parseAnswer', () => {
  it('splits paragraphs, lists and fenced code', () => {
    const nodes = parseAnswer('One\ntwo\n\n- a\n- b\n\n1. x\n2. y\n\n```sh\nls -l\n```')
    expect(nodes.map((node) => node.kind)).toEqual(['paragraph', 'list', 'list', 'code'])
    expect(nodes[1]).toMatchObject({ kind: 'list', ordered: false })
    expect(nodes[2]).toMatchObject({ kind: 'list', ordered: true })
    expect(nodes[3]).toMatchObject({ kind: 'code', text: 'ls -l' })
  })

  it('parses inline parts', () => {
    expect(inlineParts('a **b** `c` [d](/e) [2]').map((part) => part.kind)).toEqual(['text', 'strong', 'text', 'code', 'text', 'link', 'text', 'cite'])
  })

  it('keeps an image as literal text', () => {
    const parts = inlineParts('![x](https://evil.example/p.png)')
    expect(parts.length).toBeGreaterThan(0)
    expect(parts.every((part) => part.kind === 'text')).toBe(true)
  })

  it('keeps unfinished syntax as text', () => {
    for (const text of ['**bo', '[lab', '[lab](/x', '`co', '[']) {
      expect(inlineParts(text).map((part) => (part.kind === 'text' ? part.text : '')).join('')).toBe(text)
    }
  })
})
