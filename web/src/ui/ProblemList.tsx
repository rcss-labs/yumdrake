import type { ComponentPropsWithoutRef } from 'react'
import { cx } from './classnames'
import './ProblemList.css'

export interface Problem {
  file: string
  line: number
  message: string
  /** A note that stops nothing, shown apart from problems. */
  warning?: boolean
}

export interface ProblemListProps extends ComponentPropsWithoutRef<'ul'> {
  problems: Problem[]
}

export function ProblemList({ problems, className, ...rest }: ProblemListProps) {
  return (
    <ul className={cx('ui-problems', className)} {...rest}>
      {problems.map((problem, index) => (
        <li key={`${problem.file}:${problem.line}:${index}`} className={problem.warning ? 'ui-problem-warning' : undefined}>
          <span className="ui-problem-where">
            {problem.warning && <span className="ui-problem-badge">Warning</span>}{problem.line > 0 ? `${problem.file}:${problem.line}` : problem.file}</span>
          <span>{problem.message}</span>
        </li>
      ))}
    </ul>
  )
}
