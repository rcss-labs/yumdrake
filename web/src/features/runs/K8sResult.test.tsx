import { render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { K8sView } from '../../api/types'
import { k8sViewFixture } from '../../test/fixtures'
import { K8sResult } from './K8sResult'

const view: K8sView = k8sViewFixture

describe('K8sResult', () => {
  it.each([
    ['inspecting', 'Inspecting'],
    ['no_changes', 'No changes'],
    ['diffed', 'Diffed'],
    ['awaiting_approval', 'Waiting for approval'],
    ['rejected', 'Rejected'],
    ['expired', 'The approval expired'],
    ['changing', 'Changing the cluster'],
    ['waiting', 'Waiting for the workloads'],
    ['cleaning_up', 'Cleaning up'],
    ['done', 'Done'],
    ['failed', 'Failed'],
    ['cancelled', 'Cancelled'],
  ])('words the %s phase', (phase, words) => {
    render(<K8sResult view={{ phase, use: 'k8s-restart', cluster: 'c', namespace: 'n' }} />)
    expect(screen.getByText(words)).toBeInTheDocument()
  })

  it('names the namespace and the cluster, and the target when there is one', () => {
    render(<K8sResult view={view} />)
    expect(screen.getByText('Namespace shop on cluster prod-cluster')).toBeInTheDocument()
    expect(screen.getByText('Target manifests: deploy/manifests')).toBeInTheDocument()
  })

  it('leaves the target out when the step works on the whole namespace', () => {
    render(<K8sResult view={{ ...view, target: undefined }} />)
    expect(screen.queryByText(/^Target/)).not.toBeInTheDocument()
  })

  it('shows the counts of k8s-apply', () => {
    render(<K8sResult view={{ ...view, remove: 2 }} />)
    expect(screen.getByText('1 to add, 1 to change, 2 to remove')).toBeInTheDocument()
  })

  it('shows no counts for a step that has none', () => {
    render(<K8sResult view={{ phase: 'done', use: 'k8s-restart', cluster: 'c', namespace: 'n' }} />)
    expect(screen.queryByText(/to add/)).not.toBeInTheDocument()
  })

  it('cuts the commit to twelve characters and names the approvers', () => {
    render(<K8sResult view={{ ...view, approved_by: ['ana', 'ben'] }} />)
    expect(screen.getByText('Commit 0123456789ab')).toBeInTheDocument()
    expect(screen.queryByText(/0123456789abcdef/)).not.toBeInTheDocument()
    expect(screen.getByText('Approved by ana, ben')).toBeInTheDocument()
  })

  it('names the Job with its status and exit code', () => {
    render(<K8sResult view={{ phase: 'done', use: 'k8s-job', cluster: 'c', namespace: 'n', job: 'migrate-1a2b', status: 'Complete', exit_code: 0 }} />)
    expect(screen.getByText('Job migrate-1a2b, status Complete, exit code 0')).toBeInTheDocument()
  })

  it('shows a Job that has no exit code yet without one', () => {
    render(<K8sResult view={{ phase: 'failed', use: 'k8s-job', cluster: 'c', namespace: 'n', job: 'migrate-1a2b', status: 'Failed' }} />)
    expect(screen.getByText('Job migrate-1a2b, status Failed')).toBeInTheDocument()
  })

  it('shows a row per object with only the numbers it has', () => {
    const objects = [
      { kind: 'Deployment', name: 'api', change: 'change', replicas: 0, previous: 3, ready: 0 },
      { kind: 'HorizontalPodAutoscaler', name: 'api', min: 2, max: 5 },
      { kind: 'CronJob', name: 'nightly', suspend: true },
      { kind: 'Job', name: 'migrate', status: 'Complete' },
    ]
    render(<K8sResult view={{ phase: 'done', use: 'k8s-shutdown', cluster: 'c', namespace: 'n', objects }} />)
    const table = screen.getByRole('table', { name: 'Objects' })
    const rows = within(table).getAllByRole('row').slice(1)
    expect(rows.map((row) => within(row).getAllByRole('cell').map((cell) => cell.textContent))).toEqual([
      ['change', 'Deployment', 'api', 'replicas 0, previous 3, ready 0'],
      ['', 'HorizontalPodAutoscaler', 'api', 'min 2, max 5'],
      ['', 'CronJob', 'nightly', 'suspend true'],
      ['', 'Job', 'migrate', 'status Complete'],
    ])
  })

  it('shows no table without objects', () => {
    render(<K8sResult view={{ ...view, objects: null }} />)
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
  })

  it('says when the objects were cut, and that the counts are exact', () => {
    render(<K8sResult view={{ ...view, truncated: true }} />)
    expect(screen.getByText('and more, not listed (the counts above are exact)')).toBeInTheDocument()
  })

  it('says manifests, diffs and Secret data are never shown', () => {
    render(<K8sResult view={view} />)
    expect(screen.getByText('Manifests, diffs, and Secret and ConfigMap data are never shown.')).toBeInTheDocument()
  })
})
