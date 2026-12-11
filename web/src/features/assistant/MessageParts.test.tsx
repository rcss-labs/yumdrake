import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { AssistantCitation } from '../../api/types'
import { S } from './strings'
import { CitationChip, ErrorNote, RiskNote, ToolLine, citationLabel } from './MessageParts'

const base: AssistantCitation = { n: 1, handle: 'h', kind: 'run', quote: 'quoted text' }

describe('ToolLine', () => {
  it('shows the status words', () => {
    const { rerender } = render(<ToolLine name="get_run" args="7" status="ok" />)
    expect(screen.queryByText(S.toolDenied)).not.toBeInTheDocument()
    rerender(<ToolLine name="get_run" args="7" status="denied" />)
    expect(screen.getByText(S.toolDenied)).toBeInTheDocument()
    rerender(<ToolLine name="get_run" args="7" status="policy" />)
    expect(screen.getByText(S.toolPolicy)).toBeInTheDocument()
    rerender(<ToolLine name="get_run" args="7" status="error" />)
    expect(screen.getByText(S.toolError)).toBeInTheDocument()
  })

  it('renders markup as text', () => {
    render(<ToolLine name="search_docs" args="**x** <b>" status="ok" />)
    expect(screen.getByText('search_docs **x** <b>')).toBeInTheDocument()
    expect(document.querySelector('b')).toBeNull()
  })
})

describe('citationLabel', () => {
  it('labels each of the six kinds', () => {
    expect(citationLabel({ ...base, kind: 'log', leg_id: 3, seq: 12 })).toBe('log · leg 3 · line 12')
    expect(citationLabel({ ...base, kind: 'config', service: 'api', file: 'yumdrake.yaml', key: 'timeout' })).toBe(
      'api · yumdrake.yaml · timeout',
    )
    expect(citationLabel({ ...base, kind: 'doc', guide: 'turn-on', heading: 'Enable it' })).toBe('turn-on · Enable it')
    expect(citationLabel({ ...base, kind: 'run', run_id: 42 })).toBe('run #42')
    expect(citationLabel({ ...base, kind: 'audit', audit_id: 9 })).toBe('audit #9')
    expect(citationLabel({ ...base, kind: 'job', job_id: 5 })).toBe('job #5')
  })
})

describe('CitationChip', () => {
  it('calls onOpen with the citation when pressed', async () => {
    const onOpen = vi.fn()
    const citation: AssistantCitation = { ...base, n: 2, kind: 'run', run_id: 42 }
    render(<CitationChip citation={citation} onOpen={onOpen} />)
    await userEvent.click(screen.getByRole('button', { name: 'Citation 2' }))
    expect(onOpen).toHaveBeenCalledWith(citation)
  })

  it('links a doc citation with its heading anchor from the handle', () => {
    render(
      <CitationChip
        citation={{ ...base, kind: 'doc', guide: 'turn-on', heading: 'Enable it', handle: 'doc:turn-on#enable-it' }}
        onOpen={() => {}}
      />,
    )
    expect(screen.getByRole('link')).toHaveAttribute('href', '/how-to/turn-on#enable-it')
  })

  it('links a doc citation without an anchor when the handle has none', () => {
    render(
      <CitationChip citation={{ ...base, kind: 'doc', guide: 'turn-on', handle: 'doc:turn-on' }} onOpen={() => {}} />,
    )
    expect(screen.getByRole('link')).toHaveAttribute('href', '/how-to/turn-on')
  })

  it('encodes the guide in a doc link', () => {
    render(<CitationChip citation={{ ...base, kind: 'doc', guide: 'a b/c', handle: 'doc:a b/c#x' }} onOpen={() => {}} />)
    expect(screen.getByRole('link')).toHaveAttribute('href', '/how-to/a%20b%2Fc#x')
  })

  it('opens a doc citation through onOpen instead of following the link', async () => {
    const onOpen = vi.fn()
    const citation: AssistantCitation = { ...base, kind: 'doc', guide: 'turn-on', handle: 'doc:turn-on' }
    render(<CitationChip citation={citation} onOpen={onOpen} />)
    await userEvent.click(screen.getByRole('link'))
    expect(onOpen).toHaveBeenCalledWith(citation)
  })

  it('is a button, not a link, for a doc citation without a guide', () => {
    render(<CitationChip citation={{ ...base, kind: 'doc', handle: 'doc:?' }} onOpen={() => {}} />)
    expect(screen.queryByRole('link')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Citation 1' })).toBeInTheDocument()
  })
})

describe('RiskNote', () => {
  it('carries its level', () => {
    render(<RiskNote level="high" note="Deletes the volume" />)
    const note = screen.getByRole('note')
    expect(note).toHaveClass('high')
    expect(note).toHaveTextContent('Deletes the volume')
  })

  it('shows the level word from the strings', () => {
    render(<RiskNote level="medium" note="Touches two services" />)
    expect(screen.getByRole('note')).toHaveTextContent(S.riskLevel.medium)
  })
})

describe('ErrorNote', () => {
  it('is an alert with the message', () => {
    render(<ErrorNote code="provider_down" message="The model is unavailable" />)
    expect(screen.getByRole('alert')).toHaveTextContent('The model is unavailable')
  })

  it('appends the provider when one is given', () => {
    render(<ErrorNote code="provider_down" message="The model is unavailable" provider="bedrock" />)
    expect(screen.getByRole('alert')).toHaveTextContent('The model is unavailable (bedrock)')
  })
})
