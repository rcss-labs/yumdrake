import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { CodeBlock } from './CodeBlock'

describe('CodeBlock', () => {
  it('is a labelled region that keyboard users can reach to scroll it sideways', async () => {
    render(<CodeBlock label="Service definition">{'name: a-very-long-line'}</CodeBlock>)
    const region = screen.getByRole('region', { name: 'Service definition' })
    expect(region).toHaveTextContent('name: a-very-long-line')
    await userEvent.setup().tab()
    expect(region).toHaveFocus()
  })

  it('copies its text with a button that says so', async () => {
    const user = userEvent.setup()
    render(<CodeBlock label="Example">{'use: ecs-deploy'}</CodeBlock>)
    await user.click(screen.getByRole('button', { name: 'Copy' }))
    expect(await navigator.clipboard.readText()).toBe('use: ecs-deploy')
    expect(screen.getByRole('button', { name: 'Copied' })).toBeInTheDocument()
  })

  it.each([
    ['refused', { writeText: () => Promise.reject(new Error('denied')) }],
    ['missing', undefined],
  ])('does not throw, and says nothing is copied, when the clipboard is %s', async (_name, clipboard) => {
    const user = userEvent.setup()
    Object.defineProperty(navigator, 'clipboard', { value: clipboard, configurable: true })
    render(<CodeBlock label="Example">{'use: ecs-deploy'}</CodeBlock>)
    await user.click(screen.getByRole('button', { name: 'Copy' }))
    expect(screen.getByRole('button', { name: 'Copy' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Copied' })).not.toBeInTheDocument()
  })
})
