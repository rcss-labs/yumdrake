import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { ProblemList } from './ProblemList'

describe('ProblemList', () => {
  it('shows file:line and the message for each problem', () => {
    render(
      <ProblemList
        problems={[
          { file: 'services/orders.yaml', line: 14, message: 'unknown service type' },
          { file: 'services/billing.yaml', line: 3, message: 'missing name' },
        ]}
      />,
    )
    expect(screen.getByText('services/orders.yaml:14')).toBeInTheDocument()
    expect(screen.getByText('unknown service type')).toBeInTheDocument()
    expect(screen.getAllByRole('listitem')).toHaveLength(2)
  })

  it('shows the file name alone for a problem about the whole file (line 0)', () => {
    render(<ProblemList problems={[{ file: 'accounts.yaml', line: 0, message: 'file is empty' }]} />)
    expect(screen.getByText('accounts.yaml')).toBeInTheDocument()
    expect(screen.queryByText('accounts.yaml:0')).not.toBeInTheDocument()
  })

  it('marks a warning so it is not read as a problem', () => {
    render(
      <ProblemList
        problems={[
          { file: 'jobs/a.yaml', line: 12, message: 'trigger x will be refused', warning: true },
          { file: 'jobs/a.yaml', line: 3, message: 'missing name' },
        ]}
      />,
    )
    const [warning, problem] = screen.getAllByRole('listitem')
    expect(warning).toHaveClass('ui-problem-warning')
    expect(warning).toHaveTextContent('Warning')
    expect(problem).not.toHaveClass('ui-problem-warning')
    expect(problem).not.toHaveTextContent('Warning')
  })
})
