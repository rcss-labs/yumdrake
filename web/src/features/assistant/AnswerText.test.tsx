import { readFileSync } from 'node:fs'
import { fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import type { AssistantCitation } from '../../api/types'
import { AnswerText } from './AnswerText'

const citation: AssistantCitation = { n: 1, handle: 'h1', kind: 'log', quote: 'q' }

function show(text: string, extra: { citations?: AssistantCitation[]; allowedLinks?: string[]; onCite?: (c: AssistantCitation) => void } = {}) {
  return render(
    <MemoryRouter>
      <AnswerText text={text} citations={extra.citations ?? []} allowedLinks={extra.allowedLinks} onCite={extra.onCite ?? (() => {})} />
    </MemoryRouter>,
  )
}

describe('AnswerText', () => {
  it('a hostile answer renders no image and no external link', () => {
    const { container } = show('![x](https://evil.example/p.png) [click](https://evil.example) <img src=x onerror=alert(1)> <a href="javascript:alert(1)">y</a>')
    expect(container.querySelector('img')).toBeNull()
    expect(container.querySelector('a[href^="http"]')).toBeNull()
    expect(container.querySelector('a[href^="javascript"]')).toBeNull()
    expect(container).toHaveTextContent('click (https://evil.example)')
    expect(container).toHaveTextContent('<img src=x onerror=alert(1)>')
  })

  it('in-app links are links', () => {
    show('[run](/runs/4812)')
    expect(screen.getByRole('link', { name: 'run' })).toHaveAttribute('href', '/runs/4812')
  })

  it('protocol-relative and backslash targets are text', () => {
    const { container } = show('[a](//evil.example) [b](/\\evil.example)')
    expect(container.querySelector('a')).toBeNull()
    expect(container).toHaveTextContent('a (//evil.example)')
  })

  it('an allowed repository link is a link with noopener', () => {
    show('[repo](https://git.example/org/r)', { allowedLinks: ['https://git.example/org/r'] })
    const link = screen.getByRole('link', { name: 'repo' })
    expect(link).toHaveAttribute('href', 'https://git.example/org/r')
    expect(link).toHaveAttribute('rel', 'noopener noreferrer')
    expect(link).toHaveAttribute('target', '_blank')
  })

  it('citation markers with a citation are buttons and call onCite', () => {
    const onCite = vi.fn()
    show('see [1]', { citations: [citation], onCite })
    fireEvent.click(screen.getByRole('button', { name: 'Citation 1' }))
    expect(onCite).toHaveBeenCalledWith(citation)
  })

  it('a marker without a citation stays text', () => {
    show('see [3]', { citations: [citation] })
    expect(screen.queryByRole('button')).toBeNull()
    expect(screen.getByText('see [3]')).toBeInTheDocument()
  })

  it('renders bold, code, lists and fenced blocks', () => {
    const { container } = show('**b** and `c`\n\n- one\n- two\n\n1. first\n\n```\nraw <b>\n```')
    expect(container.querySelector('strong')).toHaveTextContent('b')
    expect(container.querySelectorAll('ul li')).toHaveLength(2)
    expect(container.querySelectorAll('ol li')).toHaveLength(1)
    expect(container.querySelector('pre code')).toHaveTextContent('raw <b>')
  })

  it('never throws on any prefix', () => {
    const fixture = 'Intro **bold text** and `code` with [link](/runs/1) and ![img](https://x.example/a.png) [1].\n\n- item **one**\n- item [two](https://evil.example)\n\n1. first\n\n```sh\nls -l\n```\n\nTail <b>html</b> &amp; more [2](x) text to pad the fixture out to three hundred characters.'
    for (let end = 0; end <= fixture.length; end += 1) {
      const { unmount } = show(fixture.slice(0, end), { citations: [citation] })
      unmount()
    }
  })

  it('the source never sets inner HTML', () => {
    for (const file of ['AnswerText.tsx', 'answerModel.ts']) {
      const source = readFileSync(new URL(file, import.meta.url), 'utf8')
      expect(source).not.toMatch(/dangerouslySetInnerHTML|innerHTML/)
    }
  })
})
