import { render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import { Markdown, markdownHeadings, markdownSection } from './Markdown'

function show(source: string) {
  return render(<Markdown source={source} />)
}

describe('Markdown', () => {
  it('gives headings GitHub-style ids and numbers duplicates', () => {
    show('# Top\n\n## Every field at a glance\n\n### Step 1: accounts.yaml\n\n#### Block: env_files\n\n## Same\n\n## Same')
    expect(screen.getByRole('heading', { level: 1, name: 'Top' })).toHaveAttribute('id', 'top')
    expect(screen.getByRole('heading', { level: 2, name: 'Every field at a glance' })).toHaveAttribute('id', 'every-field-at-a-glance')
    expect(screen.getByRole('heading', { level: 3, name: 'Step 1: accounts.yaml' })).toHaveAttribute('id', 'step-1-accountsyaml')
    expect(screen.getByRole('heading', { level: 4, name: 'Block: env_files' })).toHaveAttribute('id', 'block-env_files')
    const same = screen.getAllByRole('heading', { name: 'Same' })
    expect(same.map((heading) => heading.id)).toEqual(['same', 'same-1'])
  })

  it('shifts heading levels by baseLevel', () => {
    render(<Markdown source={'# Top\n\n## Sub'} baseLevel={2} />)
    expect(screen.getByRole('heading', { level: 2, name: 'Top' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { level: 3, name: 'Sub' })).toBeInTheDocument()
  })

  it('lists the headings with level, plain text and id', () => {
    expect(markdownHeadings('# A\n\n## `code` and **bold**\n\ntext\n\n```\n## not a heading\n```\n')).toEqual([
      { level: 1, text: 'A', id: 'a' },
      { level: 2, text: 'code and bold', id: 'code-and-bold' },
    ])
  })

  it('renders unordered and ordered lists', () => {
    show('- one\n- two\n\n1. first\n2. second')
    const [bullets, numbers] = [screen.getAllByRole('list')[0]!, screen.getAllByRole('list')[1]!]
    expect(bullets.tagName).toBe('UL')
    expect(within(bullets).getAllByRole('listitem').map((item) => item.textContent)).toEqual(['one', 'two'])
    expect(numbers.tagName).toBe('OL')
    expect(within(numbers).getAllByRole('listitem').map((item) => item.textContent)).toEqual(['first', 'second'])
  })

  it('renders a pipe table with inline code in a cell', () => {
    show('| File | Question |\n| --- | --- |\n| `accounts.yaml` | Which **accounts**? |\n| two | row |')
    const table = screen.getByRole('table')
    expect(within(table).getAllByRole('columnheader').map((cell) => cell.textContent)).toEqual(['File', 'Question'])
    const row = within(table).getAllByRole('row')[1]!
    expect(within(row).getByText('accounts.yaml').tagName).toBe('CODE')
    expect(row).toHaveTextContent('Which accounts?')
    expect(within(table).getAllByRole('row')).toHaveLength(3)
  })

  it('renders a fenced block as a code region with its text intact', () => {
    show('```yaml\nname: api\nitems:\n  - a\n```')
    const region = screen.getByRole('region', { name: 'yaml example' })
    expect(region.textContent).toBe('name: api\nitems:\n  - a')
  })

  it('labels a fence without a language as an example', () => {
    show('```\nplain\n```')
    expect(screen.getByRole('region', { name: 'example' })).toHaveTextContent('plain')
  })

  it('renders a blockquote as a callout', () => {
    show('> **Why?** Because.\n> Second line.')
    const callout = screen.getByRole('complementary')
    expect(callout).toHaveTextContent('Why? Because. Second line.')
    expect(within(callout).getByText('Why?').tagName).toBe('STRONG')
  })

  it('links in-page anchors, opens web links in a new tab and shows other links as text', () => {
    show('[here](#top) and [web](https://example.com/x) and [doc](../yaml-reference.md)')
    expect(screen.getByRole('link', { name: 'here' })).toHaveAttribute('href', '#top')
    expect(screen.getByRole('link', { name: 'here' })).not.toHaveAttribute('target')
    const web = screen.getByRole('link', { name: 'web' })
    expect(web).toHaveAttribute('target', '_blank')
    expect(web).toHaveAttribute('rel', 'noopener noreferrer')
    expect(screen.queryByRole('link', { name: 'doc' })).not.toBeInTheDocument()
    expect(screen.getByText(/doc/)).toBeInTheDocument()
  })

  it('never makes a link out of an address that is not a web address', () => {
    const { container } = show('[run](javascript:alert(1)) and [mail](mailto:a@example.com) and [file](file:///etc/hosts)')
    expect(screen.queryAllByRole('link')).toEqual([])
    expect(container).toHaveTextContent('run')
  })

  it('keeps inline code literal', () => {
    show("Use `'^v?\\d+\\.\\d+$'` and `<owner>/<repo>` but `**not bold** [x](#y)`.")
    expect(screen.getByText("'^v?\\d+\\.\\d+$'").tagName).toBe('CODE')
    expect(screen.getByText('<owner>/<repo>').tagName).toBe('CODE')
    const literal = screen.getByText('**not bold** [x](#y)')
    expect(literal.tagName).toBe('CODE')
    expect(literal.children).toHaveLength(0)
  })

  it('keeps unrecognised syntax visible as plain text', () => {
    const { container } = show('Some *emphasis* and ~~gone~~ and **unclosed')
    expect(container).toHaveTextContent('Some *emphasis* and ~~gone~~ and **unclosed')
  })

  it('lets a page decide where a link goes: an in-app address becomes a link, nothing keeps the text', () => {
    const resolveLink = (href: string) => (href === 'guide.md#a' ? '/how-to/guide#a' : undefined)
    render(
      <MemoryRouter>
        <Markdown source="[go](guide.md#a) and [gone](other.md) and [web](https://example.com)" resolveLink={resolveLink} />
      </MemoryRouter>,
    )
    expect(screen.getByRole('link', { name: 'go' })).toHaveAttribute('href', '/how-to/guide#a')
    expect(screen.queryByRole('link', { name: 'gone' })).not.toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'web' })).toHaveAttribute('target', '_blank')
  })

  it('also asks the page about a link to a heading of the same document', () => {
    render(
      <MemoryRouter>
        <Markdown source="[here](#nowhere)" resolveLink={() => undefined} />
      </MemoryRouter>,
    )
    expect(screen.queryByRole('link')).not.toBeInTheDocument()
  })

  it('can place a heading level above the base, never below h1', () => {
    render(<Markdown source={'### Deep\n\n#### Deeper'} baseLevel={0} />)
    expect(screen.getByRole('heading', { level: 2, name: 'Deep' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { level: 3, name: 'Deeper' })).toBeInTheDocument()
  })
})

describe('markdownSection', () => {
  const source = ['# T', '', '## A', 'a text', '', '### A1', 'a1 text', '', '## B', 'b text', '```', '## not a heading', '```', '', '### Same', 'first', '', '### Same', 'second'].join('\n')

  it('returns the text under a heading up to the next heading of the same or a higher level', () => {
    expect(markdownSection(source, 'A')).toBe('a text\n\n### A1\na1 text\n')
    expect(markdownSection(source, 'A1')).toBe('a1 text\n')
  })

  it('keeps a fenced line that looks like a heading', () => {
    expect(markdownSection(source, 'B')).toContain('## not a heading')
  })

  it('picks one of several equal headings by position and finds nothing for an unknown one', () => {
    expect(markdownSection(source, 'Same')).toBe('first\n')
    expect(markdownSection(source, 'Same', 1)).toBe('second')
    expect(markdownSection(source, 'Same', 2)).toBeUndefined()
    expect(markdownSection(source, 'Nope')).toBeUndefined()
  })
})
