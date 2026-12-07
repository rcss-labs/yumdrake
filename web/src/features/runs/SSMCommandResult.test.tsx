import { render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { SSMCommandResult as SSMCommandResultData } from '../../api/types'
import { SSMCommandResult } from './SSMCommandResult'

const result: SSMCommandResultData = {
  command_id: '6c1f0a2e-91d4-4b7e-8a3c-0d5e7f9a1b2c',
  instances: [
    { id: 'i-0abc123', name: 'jump-1', status: 'Success', exit_code: 0 },
    { id: 'i-0def456', status: 'Failed', exit_code: 3 },
    { id: 'i-0fed789', name: 'jump-3', status: 'TimedOut' },
  ],
}

describe('SSMCommandResult', () => {
  it('renders the ssm-command result', () => {
    render(<SSMCommandResult result={result} />)
    const table = screen.getByRole('table', { name: `Command ${result.command_id}` })
    expect(within(table).getAllByRole('columnheader').map((header) => header.textContent)).toEqual(['Instance', 'Name', 'Status', 'Exit code'])

    const rows = within(table).getAllByRole('row').slice(1)
    expect(rows.map((row) => within(row).getAllByRole('cell').map((cell) => cell.textContent))).toEqual([
      ['i-0abc123', 'jump-1', 'Success', '0'],
      ['i-0def456', '', 'Failed', '3'],
      ['i-0fed789', 'jump-3', 'TimedOut', ''],
    ])
  })

  it('says how many instances were not started', () => {
    render(<SSMCommandResult result={{ ...result, not_started: 2 }} />)
    expect(screen.getByText('2 instances not started')).toBeInTheDocument()
  })

  it('says one instance in the singular and says nothing when none were left out', () => {
    const { unmount } = render(<SSMCommandResult result={{ ...result, not_started: 1 }} />)
    expect(screen.getByText('1 instance not started')).toBeInTheDocument()
    unmount()
    render(<SSMCommandResult result={{ ...result, not_started: 0 }} />)
    expect(screen.queryByText(/not started/)).not.toBeInTheDocument()
  })
})
