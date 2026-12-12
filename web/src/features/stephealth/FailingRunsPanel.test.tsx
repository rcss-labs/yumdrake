import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { renderApp } from '../../test/render'
import { requests } from '../../test/server'
import { FailingRunsPanel } from './FailingRunsPanel'

const scope = { label: '', environment: '', days: 14 }

function rowOfRun(runId: number): HTMLElement {
  return screen.getByRole('link', { name: `#${runId}` }).closest('tr') as HTMLElement
}

describe('the failing runs panel', () => {
  it('lists each failing run with a link to it', async () => {
    renderApp(<FailingRunsPanel scope={scope} use="verify" service="backend-api" onClose={vi.fn()} />)
    const table = await screen.findByRole('table', { name: 'Recent failing runs' })
    // One header row and five failing runs.
    expect(within(table).getAllByRole('row')).toHaveLength(6)
    expect(screen.getByRole('link', { name: '#812' })).toHaveAttribute('href', '/runs/812')
  })

  it('words each retry outcome', async () => {
    renderApp(<FailingRunsPanel scope={scope} use="verify" service="backend-api" onClose={vi.fn()} />)
    await screen.findByRole('table', { name: 'Recent failing runs' })
    const retryCell = (runId: number) => within(rowOfRun(runId)).getAllByRole('cell')[7]!

    expect(retryCell(812).textContent).toBe('Passed on re-run #813')
    expect(within(retryCell(812)).getByRole('link', { name: '#813' })).toHaveAttribute('href', '/runs/813')
    expect(retryCell(805).textContent).toBe('Passed in the same run')
    expect(retryCell(790).textContent).toBe('Failed again in #791')
    expect(within(retryCell(790)).getByRole('link', { name: '#791' })).toHaveAttribute('href', '/runs/791')
    expect(retryCell(770).textContent).toBe('Re-run after a change: #772')
    expect(within(retryCell(770)).getByRole('link', { name: '#772' })).toHaveAttribute('href', '/runs/772')
    expect(retryCell(760).textContent).toBe('No re-run yet')
  })

  it('shows that a run passed on a later try', async () => {
    renderApp(<FailingRunsPanel scope={scope} use="verify" service="backend-api" onClose={vi.fn()} />)
    await screen.findByRole('table', { name: 'Recent failing runs' })
    expect(within(rowOfRun(805)).getByText('Passed on try 2')).toBeInTheDocument()
  })

  it('says when the step has no failures', async () => {
    renderApp(<FailingRunsPanel scope={scope} use="ecs-deploy" service="worker" onClose={vi.fn()} />)
    expect(await screen.findByText('No failures of this step in the period')).toBeInTheDocument()
  })

  it('calls onClose', async () => {
    const onClose = vi.fn()
    renderApp(<FailingRunsPanel scope={scope} use="verify" service="backend-api" onClose={onClose} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Close' }))
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('asks the server for the row and the filters', async () => {
    const { unmount } = renderApp(<FailingRunsPanel scope={scope} use="verify" service="backend-api" onClose={vi.fn()} />)
    await screen.findByRole('table', { name: 'Recent failing runs' })
    const first = new URLSearchParams(requests.find((r) => r.path === '/api/v1/analytics/step-health/failures')!.search)
    expect(first.get('use')).toBe('verify')
    expect(first.get('service')).toBe('backend-api')
    expect(first.get('days')).toBe('14')
    unmount()

    renderApp(
      <FailingRunsPanel scope={{ label: 'prod', environment: 'prod-eu', days: 7 }} use="verify" service="backend-api" onClose={vi.fn()} />,
    )
    await screen.findByRole('table', { name: 'Recent failing runs' })
    const scoped = new URLSearchParams(requests.filter((r) => r.path === '/api/v1/analytics/step-health/failures').at(-1)!.search)
    expect(scoped.get('label')).toBe('prod')
    expect(scoped.get('environment')).toBe('prod-eu')
    expect(scoped.get('days')).toBe('7')
  })
})
