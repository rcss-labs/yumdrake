import { render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { TerragruntSummary, TerragruntUnit } from '../../api/types'
import { TerragruntResult } from './TerragruntResult'

const network: TerragruntUnit = { unit: 'network', add: 1, change: 0, destroy: 0, changes: [{ address: 'aws_vpc.main', actions: ['create'] }] }

const summary: TerragruntSummary = {
  units: [
    network,
    {
      unit: 'app',
      add: 1,
      change: 1,
      destroy: 2,
      changes: [
        { address: 'aws_instance.web', actions: ['delete', 'create'] },
        { address: 'aws_s3_bucket.logs', actions: ['delete'] },
        { address: 'aws_iam_role.app', actions: ['update'] },
      ],
    },
  ],
  add: 2,
  change: 1,
  destroy: 2,
}

describe('TerragruntResult', () => {
  it.each([
    ['planning', 'Planning'],
    ['planned', 'Planned'],
    ['no_changes', 'No changes'],
    ['destroy_refused', 'Refused: the plan destroys resources and allow_destroy is not set'],
    ['awaiting_approval', 'Waiting for approval'],
    ['rejected', 'Rejected'],
    ['expired', 'The approval expired'],
    ['applying', 'Applying the saved plan'],
    ['applied', 'Applied'],
    ['failed', 'Failed'],
    ['cancelled', 'Cancelled'],
  ])('words the %s phase', (phase, words) => {
    render(<TerragruntResult view={{ phase }} />)
    expect(screen.getByText(words)).toBeInTheDocument()
  })

  it('shows the totals of the summary', () => {
    render(<TerragruntResult view={{ phase: 'planned', summary }} />)
    expect(screen.getByText('2 to add, 1 to change, 2 to destroy')).toBeInTheDocument()
  })

  it('shows a table per unit, captioned with the unit path, and the actions of each change', () => {
    render(<TerragruntResult view={{ phase: 'planned', summary }} />)
    const app = screen.getByRole('table', { name: 'app' })
    expect(within(app).getAllByRole('row').slice(1).map((row) => within(row).getAllByRole('cell').map((cell) => cell.textContent))).toEqual([
      ['aws_instance.web', 'replace'],
      ['aws_s3_bucket.logs', 'destroy'],
      ['aws_iam_role.app', 'update'],
    ])
    expect(screen.getByRole('table', { name: 'network' })).toBeInTheDocument()
  })

  it('marks a replace and a destroy', () => {
    render(<TerragruntResult view={{ phase: 'planned', summary }} />)
    const app = screen.getByRole('table', { name: 'app' })
    expect(within(app).getByText('replace').tagName).toBe('STRONG')
    expect(within(app).getByText('destroy').tagName).toBe('STRONG')
    expect(within(app).queryByText('update')?.tagName).not.toBe('STRONG')
  })

  it('shows the counts of each unit next to its table', () => {
    render(<TerragruntResult view={{ phase: 'planned', summary }} />)
    expect(screen.getByText('network: 1 to add, 0 to change, 0 to destroy')).toBeInTheDocument()
    expect(screen.getByText('app: 1 to add, 1 to change, 2 to destroy')).toBeInTheDocument()
  })

  it('says when the changes of a unit were cut, and that the counts are exact', () => {
    const truncated: TerragruntSummary = { ...summary, units: [{ ...network, truncated: true }] }
    render(<TerragruntResult view={{ phase: 'planned', summary: truncated }} />)
    expect(screen.getByText('and more, not listed (the counts above are exact)')).toBeInTheDocument()
  })

  it('says a unit without changes has none', () => {
    const quiet = { units: [{ unit: 'dns', add: 0, change: 0, destroy: 0 }], add: 0, change: 0, destroy: 0 }
    render(<TerragruntResult view={{ phase: 'no_changes', summary: quiet }} />)
    expect(screen.getByRole('table', { name: 'dns' })).toHaveTextContent('No changes')
  })

  it('shows totals and no tables for a summary without units', () => {
    render(<TerragruntResult view={{ phase: 'planned', summary: { units: [], add: 0, change: 0, destroy: 0 } }} />)
    expect(screen.getByText('0 to add, 0 to change, 0 to destroy')).toBeInTheDocument()
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
  })

  it('names the approvers and the commit, cut to twelve characters', () => {
    render(<TerragruntResult view={{ phase: 'applied', approved_by: ['ana', 'ben'], commit: '0123456789abcdef0123' }} />)
    expect(screen.getByText('Approved by ana, ben')).toBeInTheDocument()
    expect(screen.getByText('Commit 0123456789ab')).toBeInTheDocument()
    expect(screen.queryByText(/0123456789abcdef/)).not.toBeInTheDocument()
  })

  it('points to the log for the full output', () => {
    render(<TerragruntResult view={{ phase: 'planned', summary }} />)
    expect(screen.getByText("The full output is in the step's log.")).toBeInTheDocument()
  })
})
